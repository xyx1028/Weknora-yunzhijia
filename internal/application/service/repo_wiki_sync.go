package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource/connector/gitlabwiki"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrRepoWikiBusy means another round for the same binding is still running.
// The design allows one generation per binding: a manual click that lands on
// top of a scheduled run joins the running record instead of starting a second
// analysis.
var ErrRepoWikiBusy = errors.New("a sync for this data source is already running")

// RepoWikiTargetResolver pins the revision a round works from and supplies the
// credential git authenticates with. Implemented by the gitlab_wiki connector.
type RepoWikiTargetResolver interface {
	ResolveTarget(ctx context.Context, cfg *types.DataSourceConfig) (*gitlabwiki.Target, error)
	AccessToken(cfg *types.DataSourceConfig) string
}

// RepoWikiStageError carries the stage a failed round reached, so the sync log
// can show "analysis failed" rather than a bare error string.
type RepoWikiStageError struct {
	Stage string
	Err   error
}

func (e *RepoWikiStageError) Error() string {
	return fmt.Sprintf("%s: %v", e.Stage, e.Err)
}

func (e *RepoWikiStageError) Unwrap() error { return e.Err }

func stageError(stage string, err error) error {
	return &RepoWikiStageError{Stage: stage, Err: err}
}

// RepoWikiStageOf reports the stage a sync error stopped at, defaulting to the
// connect stage for errors raised before any work started.
func RepoWikiStageOf(err error) string {
	var staged *RepoWikiStageError
	if errors.As(err, &staged) {
		return staged.Stage
	}
	return types.RepoWikiStageConnect
}

// RepoWikiSyncInput is one round's immutable input, captured when the task
// starts so a configuration edit mid-run cannot change what is published.
type RepoWikiSyncInput struct {
	DataSource    *types.DataSource
	KnowledgeBase *types.KnowledgeBase
	Config        *types.DataSourceConfig
	Cursor        *types.SyncCursor
	Trigger       string
}

// RepoWikiSyncOutput is what the caller persists: the counts for the sync log,
// the run detail, and the cursor for the next round.
type RepoWikiSyncOutput struct {
	Result types.SyncResult
	Detail types.RepoWikiSyncDetail
	Cursor *types.SyncCursor
}

// RepoWikiSyncService runs one GitLab source-code Wiki round: pin the commit,
// refresh the working copy, generate module documentation, validate it, and
// publish it into the knowledge base's wiki.
type RepoWikiSyncService struct {
	wiki      repowiki.WikiWriter
	resolver  RepoWikiTargetResolver
	checkout  repowiki.Checkout
	generator repowiki.Generator
	// workRoot is the parent of every binding's working copy and staging dir.
	workRoot string
	now      func() time.Time

	mu      sync.Mutex
	running map[string]struct{}
}

// NewRepoWikiSyncService wires the source-code Wiki pipeline. workRoot is
// where per-binding working copies live; it defaults to a temp-dir subfolder
// so a deployment that did not configure one still works.
func NewRepoWikiSyncService(
	wiki repowiki.WikiWriter,
	resolver RepoWikiTargetResolver,
	checkout repowiki.Checkout,
	generator repowiki.Generator,
	workRoot string,
) *RepoWikiSyncService {
	if strings.TrimSpace(workRoot) == "" {
		workRoot = filepath.Join(os.TempDir(), "weknora-repo-wiki")
	}
	return &RepoWikiSyncService{
		wiki:      wiki,
		resolver:  resolver,
		checkout:  checkout,
		generator: generator,
		workRoot:  workRoot,
		now:       time.Now,
		running:   make(map[string]struct{}),
	}
}

// Sync executes one round. Errors are RepoWikiStageError values so the caller
// records which stage failed; on failure the previously published pages stay
// exactly as they are.
func (s *RepoWikiSyncService) Sync(ctx context.Context, in RepoWikiSyncInput) (*RepoWikiSyncOutput, error) {
	if in.DataSource == nil || in.Config == nil {
		return nil, stageError(types.RepoWikiStageConnect, errors.New("data source configuration is missing"))
	}
	ds := in.DataSource
	if !s.acquire(ds.ID) {
		return nil, ErrRepoWikiBusy
	}
	defer s.release(ds.ID)

	cfg, err := gitlabwiki.ParseConfig(in.Config)
	if err != nil {
		return nil, stageError(types.RepoWikiStageConnect, err)
	}
	if in.KnowledgeBase == nil || !in.KnowledgeBase.IsWikiEnabled() {
		return nil, stageError(types.RepoWikiStageConnect,
			errors.New("the target knowledge base does not have Wiki enabled"))
	}
	if s.resolver == nil || s.checkout == nil || s.generator == nil || s.wiki == nil {
		return nil, stageError(types.RepoWikiStageConnect,
			errors.New("source-code Wiki sync is not configured on this deployment"))
	}

	target, err := s.resolver.ResolveTarget(ctx, in.Config)
	if err != nil {
		return nil, stageError(types.RepoWikiStageConnect, err)
	}

	fingerprint := cfg.Fingerprint()
	state := repowiki.StateFromCursor(in.Cursor)
	detail := types.RepoWikiSyncDetail{
		Trigger:         in.Trigger,
		Commit:          target.Commit,
		Project:         target.ProjectPath,
		Ref:             target.Ref,
		PublishedCommit: state.PublishedCommit,
	}

	if state.UpToDate(target.Commit, fingerprint) {
		// Nothing to analyse: the branch head is already published under this
		// configuration and no page is waiting. The round costs one API call.
		detail.Mode = types.RepoWikiModeNone
		detail.Stage = types.RepoWikiStageDone
		logger.Infof(ctx, "[RepoWiki] no changes: ds=%s commit=%s", ds.ID, target.ShortCommit)
		return &RepoWikiSyncOutput{
			Detail: detail,
			Cursor: state.ToCursor(s.now().UTC()),
		}, nil
	}

	repoDir, stagingDir, err := s.bindingDirs(ds)
	if err != nil {
		return nil, stageError(types.RepoWikiStageFetch, err)
	}

	token := s.resolver.AccessToken(in.Config)
	if err := s.checkout.Prepare(ctx, repowiki.CheckoutRequest{
		Dir:       repoDir,
		RemoteURL: target.CloneURL,
		Token:     token,
		Ref:       target.Ref,
		Commit:    target.Commit,
	}); err != nil {
		return nil, stageError(types.RepoWikiStageFetch, errors.New(repowiki.Redact(err, token)))
	}

	incremental := state.CanUpdateIncrementally(fingerprint) && hasPreviousArtifacts(stagingDir)
	if !incremental {
		// A changed configuration or a missing previous analysis means the
		// old staging state cannot be extended; start from a clean directory.
		if err := os.RemoveAll(stagingDir); err != nil {
			return nil, stageError(types.RepoWikiStageAnalyze, err)
		}
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, stageError(types.RepoWikiStageAnalyze, err)
	}

	detail.Mode = types.RepoWikiModeFull
	if incremental {
		detail.Mode = types.RepoWikiModeIncremental
	}
	logger.Infof(ctx, "[RepoWiki] generating: ds=%s project=%s ref=%s commit=%s mode=%s",
		ds.ID, target.ProjectPath, target.Ref, target.ShortCommit, detail.Mode)

	if err := s.generator.Generate(ctx, repowiki.GenerateRequest{
		RepoDir:      repoDir,
		OutputDir:    stagingDir,
		Language:     cfg.Language,
		DocType:      gitlabwiki.DefaultDocType,
		ModelID:      cfg.ModelID,
		IncludePaths: cfg.IncludePaths,
		ExcludePaths: cfg.ExcludePaths,
		Incremental:  incremental,
	}); err != nil {
		return nil, stageError(types.RepoWikiStageAnalyze, errors.New(repowiki.Redact(err, token)))
	}

	artifacts, err := repowiki.LoadArtifacts(stagingDir)
	if err != nil {
		return nil, stageError(types.RepoWikiStageValidate, err)
	}

	outcome, err := repowiki.Publish(ctx, s.wiki, repowiki.PublishRequest{
		DataSourceID:    ds.ID,
		TenantID:        ds.TenantID,
		KnowledgeBaseID: ds.KnowledgeBaseID,
		FolderPath:      cfg.FolderPath,
		ProjectID:       target.ProjectID,
		Project:         target.ProjectPath,
		ProjectWebURL:   target.WebURL,
		Ref:             target.Ref,
		Commit:          target.Commit,
		Artifacts:       artifacts,
		SourceExists:    repoFileExists(repoDir),
		SourceHeading:   sourceHeading(cfg.Language),
		Now:             s.now,
	})
	if err != nil {
		return nil, stageError(types.RepoWikiStagePublish, err)
	}

	detail.Stage = types.RepoWikiStagePublish
	// The sync record keeps a sample; the retry list in the cursor stays whole.
	detail.Conflicts = cappedSlugs(outcome.Conflicts)
	detail.Pending = cappedSlugs(outcome.Pending)

	next := repowiki.State{
		GeneratedCommit: target.Commit,
		Fingerprint:     fingerprint,
		PublishedCommit: state.PublishedCommit,
		Pending:         outcome.Pending,
	}
	if len(outcome.Pending) == 0 {
		// Only a round that published every page it had to may advance the
		// full-publish cursor; otherwise the next round would see "no changes".
		next.PublishedCommit = target.Commit
		detail.Stage = types.RepoWikiStageDone
	}
	detail.PublishedCommit = next.PublishedCommit

	result := types.SyncResult{
		Total:   len(artifacts.Pages),
		Created: outcome.Created,
		Updated: outcome.Updated,
		// Conflicts count as skipped pages: the generator produced them but
		// the stored (human) version was kept. detail.Conflicts has the list.
		Skipped: outcome.Skipped + len(outcome.Conflicts),
		Failed:  len(outcome.Pending),
		Errors:  outcome.Errors,
	}
	logger.Infof(ctx,
		"[RepoWiki] published: ds=%s commit=%s created=%d updated=%d skipped=%d conflicts=%d pending=%d",
		ds.ID, target.ShortCommit, result.Created, result.Updated, outcome.Skipped,
		len(outcome.Conflicts), len(outcome.Pending))

	return &RepoWikiSyncOutput{
		Result: result,
		Detail: detail,
		Cursor: next.ToCursor(s.now().UTC()),
	}, nil
}

// repoWikiDetailSlugCap bounds the slug lists stored in a sync record, which is
// persisted as jsonb and returned in every sync-log listing. The counts in
// SyncResult stay exact.
const repoWikiDetailSlugCap = 50

func cappedSlugs(slugs []string) []string {
	if len(slugs) <= repoWikiDetailSlugCap {
		return slugs
	}
	return slugs[:repoWikiDetailSlugCap]
}

// acquire takes the per-binding execution slot (design §5.2). It is the
// in-process half of the guard; the scheduler already refuses to start a round
// while a previous one is recorded as running.
func (s *RepoWikiSyncService) acquire(dsID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = make(map[string]struct{})
	}
	if _, busy := s.running[dsID]; busy {
		return false
	}
	s.running[dsID] = struct{}{}
	return true
}

func (s *RepoWikiSyncService) release(dsID string) {
	s.mu.Lock()
	delete(s.running, dsID)
	s.mu.Unlock()
}

// bindingDirs returns the working copy and staging directory of one binding.
// They are scoped by workspace and data source so two bindings never share a
// checkout or overwrite each other's artifacts.
func (s *RepoWikiSyncService) bindingDirs(ds *types.DataSource) (string, string, error) {
	id := sanitizePathSegment(ds.ID)
	if id == "" {
		return "", "", errors.New("data source id is required for the working copy")
	}
	base := filepath.Join(s.workRoot, fmt.Sprintf("t%d", ds.TenantID), id)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", fmt.Errorf("create working directory: %w", err)
	}
	return filepath.Join(base, "repo"), filepath.Join(base, "staging"), nil
}

// sanitizePathSegment keeps only characters that are safe in a directory name,
// so an identifier can never escape workRoot.
func sanitizePathSegment(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hasPreviousArtifacts reports whether the staging directory still holds the
// previous analysis an incremental run would build on.
func hasPreviousArtifacts(stagingDir string) bool {
	info, err := os.Stat(filepath.Join(stagingDir, repowiki.OverviewFile))
	return err == nil && !info.IsDir()
}

// repoFileExists builds the predicate that keeps generated source references
// honest: a path is linked only when it really exists in this checkout.
func repoFileExists(repoDir string) func(string) bool {
	root, err := filepath.Abs(repoDir)
	if err != nil {
		return func(string) bool { return false }
	}
	return func(rel string) bool {
		clean, err := repowiki.NormalizeRelPath(rel)
		if err != nil {
			return false
		}
		abs := filepath.Join(root, filepath.FromSlash(clean))
		if !strings.HasPrefix(abs, root+string(os.PathSeparator)) {
			return false
		}
		info, err := os.Stat(abs)
		return err == nil && !info.IsDir()
	}
}

func sourceHeading(language string) string {
	if language == gitlabwiki.LanguageEnglish {
		return "Source"
	}
	return "查看源码"
}
