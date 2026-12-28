package repowiki

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// fakeWiki is an in-memory stand-in for the wiki page service: enough of the
// real behaviour (slug uniqueness, version bump on content change, folder
// paths) to exercise the publish rules without a database.
type fakeWiki struct {
	pages   map[string]*types.WikiPage
	folders map[string]string
	// failSlugs makes the write of a slug fail once, for the retry test.
	failSlugs map[string]int
	// writeErr replaces the generic failure, so a test can model a refusal
	// the wiki raises on purpose.
	writeErr error
	creates  int
	updates  int
}

func (f *fakeWiki) failure() error {
	if f.writeErr != nil {
		return f.writeErr
	}
	return errors.New("simulated write failure")
}

func newFakeWiki() *fakeWiki {
	return &fakeWiki{
		pages:     map[string]*types.WikiPage{},
		folders:   map[string]string{},
		failSlugs: map[string]int{},
	}
}

func (f *fakeWiki) FindOrCreateFolderPath(
	_ context.Context, _ string, _ uint64, path []string,
) (string, []string, error) {
	key := strings.Join(path, "/")
	id, ok := f.folders[key]
	if !ok {
		id = "folder-" + key
		f.folders[key] = id
	}
	return id, path, nil
}

func (f *fakeWiki) GetPageBySlug(_ context.Context, _ string, slug string) (*types.WikiPage, error) {
	page, ok := f.pages[slug]
	if !ok {
		return nil, apprepo.ErrWikiPageNotFound
	}
	clone := *page
	return &clone, nil
}

func (f *fakeWiki) CreatePage(_ context.Context, page *types.WikiPage) (*types.WikiPage, error) {
	if f.failSlugs[page.Slug] > 0 {
		f.failSlugs[page.Slug]--
		return nil, f.failure()
	}
	if _, exists := f.pages[page.Slug]; exists {
		return nil, errors.New("duplicate slug " + page.Slug)
	}
	stored := *page
	stored.Version = 1
	f.pages[page.Slug] = &stored
	f.creates++
	clone := stored
	return &clone, nil
}

func (f *fakeWiki) UpdatePage(ctx context.Context, page *types.WikiPage) (*types.WikiPage, error) {
	existing, ok := f.pages[page.Slug]
	if !ok {
		return nil, apprepo.ErrWikiPageNotFound
	}
	if snapshot, has := types.WikiPageWriteSnapshotFromContext(ctx); has &&
		!types.WikiPageWriteSnapshotMatches(snapshot, existing) {
		return nil, apprepo.ErrWikiPageConflict
	}
	if f.failSlugs[page.Slug] > 0 {
		f.failSlugs[page.Slug]--
		return nil, f.failure()
	}
	stored := *page
	stored.Version = existing.Version
	if existing.Content != page.Content || existing.Title != page.Title {
		stored.Version++
	}
	stored.LastEditSource = types.WikiEditSourcePipeline
	f.pages[page.Slug] = &stored
	f.updates++
	clone := stored
	return &clone, nil
}

func testArtifacts() *Artifacts {
	return &Artifacts{Pages: []Page{
		{
			RelPath:     OverviewFile,
			Title:       "系统概览",
			Content:     "# 系统概览\n\n参见 [任务调度](modules/scheduler.md)。",
			SourceFiles: []string{"main.go"},
		},
		{
			RelPath: "modules/scheduler.md",
			Title:   "任务调度",
			Content: "# 任务调度\n\n调度实现见 [scheduler.go](internal/scheduler/scheduler.go)。",
		},
	}}
}

func testRequest(artifacts *Artifacts) PublishRequest {
	return PublishRequest{
		DataSourceID:    "ds-1",
		TenantID:        7,
		KnowledgeBaseID: "kb-1",
		FolderPath:      []string{"harness-go", "main"},
		ProjectID:       "42",
		Project:         "platform/harness-go",
		ProjectWebURL:   "https://gitlab.example.com/platform/harness-go",
		Ref:             "main",
		Commit:          "a13f2c0",
		Artifacts:       artifacts,
		SourceExists: func(rel string) bool {
			return rel == "main.go" || rel == "internal/scheduler/scheduler.go"
		},
		Now: func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

func pageMeta(t *testing.T, page *types.WikiPage) PageMetadata {
	t.Helper()
	var envelope map[string]PageMetadata
	if err := json.Unmarshal(page.PageMetadata, &envelope); err != nil {
		t.Fatalf("decode page metadata: %v", err)
	}
	return envelope[MetadataKey]
}

func TestPublishCreatesPagesLinksAndMetadata(t *testing.T) {
	wiki := newFakeWiki()
	req := testRequest(testArtifacts())

	outcome, err := Publish(context.Background(), wiki, req)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if outcome.Created != 2 || outcome.Updated != 0 || outcome.Skipped != 0 {
		t.Fatalf("expected two new pages, got %+v", outcome)
	}
	if len(outcome.Conflicts) != 0 || len(outcome.Pending) != 0 {
		t.Fatalf("clean first run must have no conflicts or pending pages: %+v", outcome)
	}

	overviewSlug := PageSlug("ds-1", OverviewFile)
	schedulerSlug := PageSlug("ds-1", "modules/scheduler.md")
	overview := wiki.pages[overviewSlug]
	if overview == nil || wiki.pages[schedulerSlug] == nil {
		t.Fatalf("both pages must exist, have %v", wiki.pages)
	}
	if overview.FolderID != "folder-harness-go/main" {
		t.Errorf("page must land in the configured folder, got %q", overview.FolderID)
	}
	if overview.PageType != types.WikiPageTypeConcept || overview.Status != types.WikiPageStatusPublished {
		t.Errorf("unexpected page type/status: %s/%s", overview.PageType, overview.Status)
	}
	if !strings.Contains(overview.Content, "[["+schedulerSlug+"|任务调度]]") {
		t.Errorf("document link must become a wiki link:\n%s", overview.Content)
	}
	if !strings.Contains(overview.Content, "## 查看源码") ||
		!strings.Contains(overview.Content, "/-/blob/a13f2c0/main.go") {
		t.Errorf("declared sources must be linked at the analysed commit:\n%s", overview.Content)
	}

	meta := pageMeta(t, overview)
	if meta.DataSourceID != "ds-1" || meta.Commit != "a13f2c0" || meta.Ref != "main" ||
		meta.Project != "platform/harness-go" || meta.RelPath != OverviewFile {
		t.Errorf("page provenance not recorded: %+v", meta)
	}
	if meta.ContentDigest != Digest(overview.Content) {
		t.Errorf("stored digest must match the published body")
	}
	if len(overview.SourceRefs) != 0 {
		t.Errorf("source_refs stays reserved for knowledge items, got %v", overview.SourceRefs)
	}
}

func TestPublishIsIdempotentForTheSameCommit(t *testing.T) {
	wiki := newFakeWiki()
	req := testRequest(testArtifacts())
	if _, err := Publish(context.Background(), wiki, req); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	versions := map[string]int{}
	for slug, page := range wiki.pages {
		versions[slug] = page.Version
	}

	outcome, err := Publish(context.Background(), wiki, testRequest(testArtifacts()))
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if outcome.Created != 0 || outcome.Updated != 0 || outcome.Skipped != 2 {
		t.Fatalf("re-publishing the same commit must skip every page, got %+v", outcome)
	}
	if len(wiki.pages) != 2 {
		t.Fatalf("re-publishing must not create duplicates, have %d pages", len(wiki.pages))
	}
	for slug, page := range wiki.pages {
		if page.Version != versions[slug] {
			t.Errorf("page %s version moved from %d to %d without a content change",
				slug, versions[slug], page.Version)
		}
	}
}

func TestPublishUpdatesChangedPagesOnly(t *testing.T) {
	wiki := newFakeWiki()
	if _, err := Publish(context.Background(), wiki, testRequest(testArtifacts())); err != nil {
		t.Fatalf("first publish: %v", err)
	}

	changed := testArtifacts()
	changed.Pages[1].Content += "\n\n新增小节。"
	next := testRequest(changed)
	next.Commit = "b72d610"

	outcome, err := Publish(context.Background(), wiki, next)
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if outcome.Updated != 1 {
		t.Fatalf("only the changed module should be updated, got %+v", outcome)
	}
	// The generator produced the same text for the overview, so it is left
	// untouched (its source links keep pointing at the commit it was written
	// from) and reported as skipped.
	if outcome.Skipped != 1 || outcome.Created != 0 {
		t.Fatalf("unchanged page must not count as an update: %+v", outcome)
	}
	scheduler := wiki.pages[PageSlug("ds-1", "modules/scheduler.md")]
	if !strings.Contains(scheduler.Content, "新增小节") {
		t.Errorf("updated body not stored:\n%s", scheduler.Content)
	}
	if meta := pageMeta(t, scheduler); meta.Commit != "b72d610" {
		t.Errorf("published commit not refreshed: %+v", meta)
	}
}

func TestPublishKeepsManuallyEditedPages(t *testing.T) {
	wiki := newFakeWiki()
	if _, err := Publish(context.Background(), wiki, testRequest(testArtifacts())); err != nil {
		t.Fatalf("first publish: %v", err)
	}

	slug := PageSlug("ds-1", "modules/scheduler.md")
	human := wiki.pages[slug]
	human.Content = "# 任务调度\n\n这是人工补充的说明。"
	human.Version = 2
	human.LastEditSource = types.WikiEditSourceUser

	changed := testArtifacts()
	changed.Pages[1].Content += "\n\n生成器也改了这一页。"
	next := testRequest(changed)
	next.Commit = "b72d610"

	outcome, err := Publish(context.Background(), wiki, next)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if len(outcome.Conflicts) != 1 || outcome.Conflicts[0] != slug {
		t.Fatalf("human-edited page must be reported as a conflict, got %+v", outcome.Conflicts)
	}
	if wiki.pages[slug].Content != human.Content {
		t.Errorf("human version must be preserved:\n%s", wiki.pages[slug].Content)
	}
	if outcome.Skipped != 1 {
		t.Errorf("the other page should still publish, got %+v", outcome)
	}
}

func TestPublishRefusesToTakeOverAnotherBindingsPage(t *testing.T) {
	wiki := newFakeWiki()
	req := testRequest(testArtifacts())
	slug := PageSlug("ds-1", OverviewFile)
	foreign, err := json.Marshal(map[string]PageMetadata{
		MetadataKey: {DataSourceID: "ds-other", ContentDigest: Digest("别人的内容")},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wiki.pages[slug] = &types.WikiPage{
		Slug: slug, KnowledgeBaseID: "kb-1", Content: "别人的内容", Version: 3,
		PageMetadata: types.JSON(foreign),
	}

	outcome, err := Publish(context.Background(), wiki, req)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if len(outcome.Conflicts) != 1 || outcome.Conflicts[0] != slug {
		t.Fatalf("a slug owned by another binding must conflict, got %+v", outcome.Conflicts)
	}
	if wiki.pages[slug].Content != "别人的内容" {
		t.Errorf("another binding's page must not be overwritten")
	}
}

func TestPublishRetriesFailedPageWithoutDuplicating(t *testing.T) {
	wiki := newFakeWiki()
	req := testRequest(testArtifacts())
	failing := PageSlug("ds-1", "modules/scheduler.md")
	wiki.failSlugs[failing] = 1

	first, err := Publish(context.Background(), wiki, req)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if len(first.Pending) != 1 || first.Pending[0] != failing {
		t.Fatalf("failed page must be reported as pending, got %+v", first.Pending)
	}
	if len(first.Errors) != 1 || first.Errors[0].Code != "repo_wiki_publish_failed" {
		t.Fatalf("failure sample missing: %+v", first.Errors)
	}
	if first.Created != 1 {
		t.Fatalf("the healthy page must still be published, got %+v", first)
	}

	retry, err := Publish(context.Background(), wiki, testRequest(testArtifacts()))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(retry.Pending) != 0 {
		t.Fatalf("retry should clear the pending page, got %+v", retry.Pending)
	}
	if retry.Created != 1 || retry.Skipped != 1 {
		t.Fatalf("retry must create the missing page and skip the published one, got %+v", retry)
	}
	if len(wiki.pages) != 2 {
		t.Fatalf("retry must not duplicate pages, have %d", len(wiki.pages))
	}
}

func TestPublishRejectsEmptyArtifacts(t *testing.T) {
	wiki := newFakeWiki()
	req := testRequest(&Artifacts{})
	if _, err := Publish(context.Background(), wiki, req); !errors.Is(err, ErrNoPages) {
		t.Fatalf("expected ErrNoPages, got %v", err)
	}
}

func TestPublishRefusesCollidingPageAddresses(t *testing.T) {
	// "modules/a/b.md" and "modules/a-b.md" slugify to one address: publishing
	// both would store one page carrying the second body.
	artifacts := &Artifacts{Pages: []Page{
		{RelPath: OverviewFile, Title: "概览", Content: "# 概览"},
		{RelPath: "modules/a/b.md", Title: "A·B", Content: "# A·B"},
		{RelPath: "modules/a-b.md", Title: "A-B", Content: "# A-B"},
	}}
	wiki := newFakeWiki()
	_, err := Publish(context.Background(), wiki, testRequest(artifacts))
	if !errors.Is(err, ErrSlugCollision) {
		t.Fatalf("Publish error = %v, want ErrSlugCollision", err)
	}
	if len(wiki.pages) != 0 {
		t.Fatalf("a refused pass wrote %d page(s)", len(wiki.pages))
	}
}

func TestPublishRecordsRefusedWriteAsConflict(t *testing.T) {
	ctx := context.Background()
	wiki := newFakeWiki()
	req := testRequest(testArtifacts())
	if _, err := Publish(ctx, wiki, req); err != nil {
		t.Fatalf("first publish: %v", err)
	}

	// The wiki refuses the next body on purpose and keeps its stored page.
	refused := errors.New("wiki page write dropped table rows")
	slug := PageSlug(req.DataSourceID, "modules/scheduler.md")
	wiki.failSlugs[slug] = 5
	next := testArtifacts()
	next.Pages[1].Content = "# 任务调度\n\n改写后的正文。"
	req = testRequest(next)
	req.KeepsStoredPage = func(err error) bool { return strings.Contains(err.Error(), "dropped table rows") }
	wiki.writeErr = refused

	outcome, err := Publish(ctx, wiki, req)
	if err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if len(outcome.Pending) != 0 {
		t.Fatalf("a refused write was queued for retry: %v", outcome.Pending)
	}
	if len(outcome.Conflicts) != 1 || outcome.Conflicts[0] != slug {
		t.Fatalf("conflicts = %v, want [%s]", outcome.Conflicts, slug)
	}
	if len(outcome.Errors) != 1 || outcome.Errors[0].Code != "repo_wiki_page_write_refused" {
		t.Fatalf("errors = %+v, want one repo_wiki_page_write_refused sample", outcome.Errors)
	}
}

func TestPageSlugSeparatesPathsWithoutSlugSafeCharacters(t *testing.T) {
	first := PageSlug("ds-1", "модули/планировщик.md")
	second := PageSlug("ds-1", "модули/хранилище.md")
	if first == second {
		t.Fatalf("both paths map to %q", first)
	}
	if first != PageSlug("ds-1", "модули/планировщик.md") {
		t.Fatal("slug is not stable for one path")
	}
}
