package repowiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// maxPublishErrorSamples bounds the failure samples kept for the sync log.
// The accurate count is len(PublishOutcome.Pending); this list is only what the
// drawer shows, and it is persisted as jsonb on every sync record.
const maxPublishErrorSamples = 100

// MetadataKey is the wiki page metadata field that records which binding
// published a page and from which commit.
const MetadataKey = "repo_wiki"

// ErrSlugCollision means two generated documents resolve to the same wiki
// page address, so publishing them would drop one of the two bodies.
var ErrSlugCollision = errors.New("repowiki: two generated documents map to the same wiki page")

// WikiWriter is the subset of the wiki page service the publisher needs.
// interfaces.WikiPageService satisfies it; keeping the dependency narrow is
// what lets the publish rules be tested without a database.
type WikiWriter interface {
	FindOrCreateFolderPath(ctx context.Context, kbID string, tenantID uint64, path []string) (string, []string, error)
	GetPageBySlug(ctx context.Context, kbID string, slug string) (*types.WikiPage, error)
	CreatePage(ctx context.Context, page *types.WikiPage) (*types.WikiPage, error)
	UpdatePage(ctx context.Context, page *types.WikiPage) (*types.WikiPage, error)
}

// PageMetadata is what a published page records about its origin. It is the
// only way a later round can tell its own previous output from a human edit.
type PageMetadata struct {
	DataSourceID string `json:"data_source_id"`
	ProjectID    string `json:"project_id,omitempty"`
	Project      string `json:"project,omitempty"`
	Ref          string `json:"ref,omitempty"`
	// Commit is the commit this page's text was generated from — not
	// necessarily the newest commit the binding analysed, since a module whose
	// documentation did not change is left untouched.
	Commit  string `json:"commit,omitempty"`
	RelPath string `json:"rel_path,omitempty"`
	// ContentDigest is the digest of the body as published. A stored body that
	// no longer matches it was edited outside this pipeline.
	ContentDigest string `json:"content_digest,omitempty"`
	// SourceDigest is the digest of the generator's raw markdown, before link
	// rewriting. It decides whether the generator actually changed this page:
	// comparing published bodies cannot, because they carry commit-pinned
	// source links that move with every commit.
	SourceDigest string `json:"source_digest,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
}

// PublishRequest is one publish pass: the validated artifacts plus everything
// needed to place and attribute the resulting pages.
type PublishRequest struct {
	DataSourceID    string
	TenantID        uint64
	KnowledgeBaseID string
	// FolderPath is the target wiki directory, e.g. ["harness-go", "main"].
	FolderPath []string
	// ProjectID, Project and ProjectWebURL identify the GitLab project.
	ProjectID     string
	Project       string
	ProjectWebURL string
	// Ref and Commit pin the analysed revision.
	Ref    string
	Commit string
	// Artifacts are the validated generation output.
	Artifacts *Artifacts
	// SourceExists reports whether a repository-relative path is part of this
	// checkout. Paths it rejects are never linked.
	SourceExists func(relPath string) bool
	// SourceHeading titles the appended "view source" section.
	SourceHeading string
	// KeepsStoredPage classifies a write error the wiki rejected on purpose,
	// keeping its stored body (the row guard refuses a rewrite that drops
	// table rows). Such a page is recorded as a conflict rather than retried:
	// the generator would produce the same body next round, so a retry would
	// fail identically and hold the publish cursor back forever. Nil treats
	// every write error as retryable.
	KeepsStoredPage func(error) bool
	// EnsureActive is a durable cancellation/ownership fence. It runs before
	// every publish write; an error aborts the pass without writing later pages.
	EnsureActive func(context.Context) error
	// Now supplies the publish timestamp; nil uses time.Now.
	Now      func() time.Time
	Progress func(processed, published, total int)
}

// PublishOutcome counts what the pass did, per the design's sync record.
type PublishOutcome struct {
	Created int
	Updated int
	Skipped int
	// Conflicts are slugs whose stored page was edited by a human, or is
	// owned by another binding: the stored version is kept.
	Conflicts []string
	// Pending are slugs whose write failed and must be retried.
	Pending []string
	// Errors are user-facing failure samples for the sync log.
	Errors []types.SyncItemError
	// Slugs are every slug this pass addressed, in publish order.
	Slugs []string
}

// Publish writes the artifacts into the knowledge base's wiki.
//
// The pass is idempotent by slug: a retried round finds its own pages, skips
// the ones already carrying the same content, and resumes the rest, so a
// publish interrupted halfway never produces duplicate pages or duplicate
// versions. A page whose stored body no longer matches what this binding last
// published is treated as a human edit and left alone.
func Publish(ctx context.Context, w WikiWriter, req PublishRequest) (*PublishOutcome, error) {
	if w == nil {
		return nil, errors.New("repowiki: wiki writer is required")
	}
	if req.Artifacts == nil || len(req.Artifacts.Pages) == 0 {
		return nil, ErrNoPages
	}
	if strings.TrimSpace(req.KnowledgeBaseID) == "" || strings.TrimSpace(req.DataSourceID) == "" {
		return nil, errors.New("repowiki: knowledge base and data source are required")
	}
	if err := req.ensureActive(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	folderID, _, err := w.FindOrCreateFolderPath(ctx, req.KnowledgeBaseID, req.TenantID, req.FolderPath)
	if err != nil {
		return nil, fmt.Errorf("resolve wiki folder: %w", err)
	}

	// Addresses first, bodies second: a page may link to a page published
	// later in this pass, so every slug has to be known before any body is
	// rewritten (design §4).
	slugByPath := make(map[string]string, len(req.Artifacts.Pages))
	pathBySlug := make(map[string]string, len(req.Artifacts.Pages))
	for _, page := range req.Artifacts.Pages {
		slug := PageSlug(req.DataSourceID, page.RelPath)
		// Two document paths that slugify to one address would publish as one
		// page, the second body silently replacing the first. Refuse the pass
		// instead: nothing is written, the published wiki keeps its previous
		// state and the sync record names both paths.
		if other, dup := pathBySlug[slug]; dup {
			return nil, fmt.Errorf("%w: %q and %q both map to page %q",
				ErrSlugCollision, other, page.RelPath, slug)
		}
		pathBySlug[slug] = page.RelPath
		slugByPath[page.RelPath] = slug
	}

	now := time.Now
	if req.Now != nil {
		now = req.Now
	}
	outcome := &PublishOutcome{}
	for _, page := range req.Artifacts.Pages {
		if err := req.ensureActive(ctx); err != nil {
			return outcome, err
		}
		if err := ctx.Err(); err != nil {
			return outcome, err
		}
		slug := slugByPath[page.RelPath]
		outcome.Slugs = append(outcome.Slugs, slug)
		content := req.renderPage(page, slugByPath)
		if err := req.publishPage(ctx, w, page, slug, folderID, content, now(), outcome); err != nil {
			if activeErr := req.ensureActive(ctx); activeErr != nil {
				return outcome, activeErr
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return outcome, ctxErr
			}
			outcome.Pending = append(outcome.Pending, slug)
			if len(outcome.Errors) < maxPublishErrorSamples {
				outcome.Errors = append(outcome.Errors, types.SyncItemError{
					Title:   page.Title,
					Code:    "repo_wiki_publish_failed",
					Message: err.Error(),
				})
			}
		}
		if req.Progress != nil {
			req.Progress(len(outcome.Slugs), outcome.Created+outcome.Updated, len(req.Artifacts.Pages))
		}
	}
	sort.Strings(outcome.Pending)
	sort.Strings(outcome.Conflicts)
	return outcome, nil
}

func (req PublishRequest) ensureActive(ctx context.Context) error {
	if req.EnsureActive == nil {
		return nil
	}
	return req.EnsureActive(ctx)
}

// renderPage rewrites the generated markdown for storage: relative document
// links become wiki links, repository paths become commit-pinned GitLab links,
// and the documented source files are appended as a link list.
func (req PublishRequest) renderPage(page Page, slugByPath map[string]string) string {
	sourceURL := func(rel string) (string, bool) {
		if req.SourceExists != nil && !req.SourceExists(rel) {
			return "", false
		}
		href := SourceURL(req.ProjectWebURL, req.Commit, rel)
		if href == "" {
			return "", false
		}
		return href, true
	}
	content := RewriteLinks(page.Content, page.RelPath, LinkTargets{
		Page: func(rel string) (string, bool) {
			slug, ok := slugByPath[rel]
			return slug, ok
		},
		Source: sourceURL,
	})

	links := make([]SourceLink, 0, len(page.SourceFiles))
	for _, src := range page.SourceFiles {
		href, ok := sourceURL(src)
		if !ok {
			continue
		}
		links = append(links, SourceLink{Path: src, URL: href})
	}
	heading := req.SourceHeading
	if strings.TrimSpace(heading) == "" {
		heading = "查看源码"
	}
	return AppendSourceLinks(content, heading, links)
}

// publishPage creates, updates or preserves one page.
func (req PublishRequest) publishPage(
	ctx context.Context,
	w WikiWriter,
	page Page,
	slug string,
	folderID string,
	content string,
	publishedAt time.Time,
	outcome *PublishOutcome,
) error {
	digest := Digest(content)
	meta := PageMetadata{
		DataSourceID:  req.DataSourceID,
		ProjectID:     req.ProjectID,
		Project:       req.Project,
		Ref:           req.Ref,
		Commit:        req.Commit,
		RelPath:       page.RelPath,
		ContentDigest: digest,
		SourceDigest:  Digest(page.Content),
		PublishedAt:   publishedAt.UTC().Format(time.RFC3339),
	}
	metaJSON, err := encodePageMetadata(meta)
	if err != nil {
		return err
	}

	existing, err := w.GetPageBySlug(ctx, req.KnowledgeBaseID, slug)
	if errors.Is(err, apprepo.ErrWikiPageNotFound) || (err == nil && existing == nil) {
		created := &types.WikiPage{
			TenantID:        req.TenantID,
			KnowledgeBaseID: req.KnowledgeBaseID,
			Slug:            slug,
			Title:           page.Title,
			PageType:        types.WikiPageTypeConcept,
			Status:          types.WikiPageStatusPublished,
			Content:         content,
			Summary:         page.Summary,
			FolderID:        folderID,
			PageMetadata:    metaJSON,
		}
		if err := req.ensureActive(ctx); err != nil {
			return err
		}
		if _, err := w.CreatePage(ctx, created); err != nil {
			return fmt.Errorf("create page %s: %w", slug, err)
		}
		outcome.Created++
		return nil
	}
	if err != nil {
		return fmt.Errorf("read page %s: %w", slug, err)
	}

	stored, hasMeta := decodePageMetadata(existing.PageMetadata)
	switch {
	case hasMeta && stored.DataSourceID != req.DataSourceID:
		// The slug is taken by another binding's page: never overwrite it.
		outcome.Conflicts = append(outcome.Conflicts, slug)
		return nil
	case hasMeta && stored.ContentDigest != "" && Digest(existing.Content) != stored.ContentDigest:
		// Stored body differs from what this binding last published, so a
		// human (or another tool) edited it. Keep their version.
		outcome.Conflicts = append(outcome.Conflicts, slug)
		return nil
	case !hasMeta && existing.LastEditSource == types.WikiEditSourceUser:
		outcome.Conflicts = append(outcome.Conflicts, slug)
		return nil
	}

	if hasMeta && stored.SourceDigest != "" && stored.SourceDigest == meta.SourceDigest &&
		existing.Title == page.Title && existing.FolderID == folderID {
		// The generator produced the same text for this page, so the stored
		// version (including its commit-pinned source links) stays as it is.
		// Rewriting it would bump the version of every page on every commit.
		outcome.Skipped++
		return nil
	}

	update := &types.WikiPage{
		TenantID:        existing.TenantID,
		KnowledgeBaseID: req.KnowledgeBaseID,
		Slug:            slug,
		Title:           page.Title,
		PageType:        types.WikiPageTypeConcept,
		Status:          types.WikiPageStatusPublished,
		Content:         content,
		Summary:         page.Summary,
		FolderID:        folderID,
		SortOrder:       existing.SortOrder,
		ParentSlug:      existing.ParentSlug,
		Aliases:         append(types.StringArray(nil), existing.Aliases...),
		SourceRefs:      append(types.StringArray(nil), existing.SourceRefs...),
		ChunkRefs:       append(types.StringArray(nil), existing.ChunkRefs...),
		PageMetadata:    metaJSON,
	}
	// Re-check the stored row at write time: a concurrent edit between the
	// read above and this write must lose to the human, not to the generator.
	if err := req.ensureActive(ctx); err != nil {
		return err
	}
	writeCtx := types.WithWikiPageWriteSnapshot(ctx, existing)
	if _, err := w.UpdatePage(writeCtx, update); err != nil {
		if errors.Is(err, apprepo.ErrWikiPageConflict) {
			outcome.Conflicts = append(outcome.Conflicts, slug)
			return nil
		}
		if req.KeepsStoredPage != nil && req.KeepsStoredPage(err) {
			// The wiki kept its stored body on purpose. Report it like a
			// manual-edit conflict so the round can still finish.
			outcome.Conflicts = append(outcome.Conflicts, slug)
			if len(outcome.Errors) < maxPublishErrorSamples {
				outcome.Errors = append(outcome.Errors, types.SyncItemError{
					Title:   page.Title,
					Code:    "repo_wiki_page_write_refused",
					Message: err.Error(),
				})
			}
			return nil
		}
		return fmt.Errorf("update page %s: %w", slug, err)
	}
	outcome.Updated++
	return nil
}

func encodePageMetadata(meta PageMetadata) (types.JSON, error) {
	raw, err := json.Marshal(map[string]PageMetadata{MetadataKey: meta})
	if err != nil {
		return nil, fmt.Errorf("encode page metadata: %w", err)
	}
	return types.JSON(raw), nil
}

// decodePageMetadata reads the binding metadata of a stored page. The second
// result is false for pages this feature never wrote.
func decodePageMetadata(raw types.JSON) (PageMetadata, bool) {
	if len(raw) == 0 {
		return PageMetadata{}, false
	}
	var envelope map[string]PageMetadata
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return PageMetadata{}, false
	}
	meta, ok := envelope[MetadataKey]
	if !ok || meta.DataSourceID == "" {
		return PageMetadata{}, false
	}
	return meta, true
}
