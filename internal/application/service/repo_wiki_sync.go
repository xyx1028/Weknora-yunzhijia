package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/gitlabwiki"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrRepoWikiBusy means another round for the same binding is still running.
// The design allows one generation per binding: a manual click that lands on
// top of a scheduled run joins the running record instead of starting a second
// analysis.
var ErrRepoWikiBusy = errors.New(types.SyncAlreadyRunningMessage)

// RepoWikiTargetResolver pins the revision a round works from and supplies the
// credential git authenticates with. Implemented by the gitlab_wiki connector.
type RepoWikiTargetResolver interface {
	ResolveTarget(ctx context.Context, cfg *types.DataSourceConfig) (*gitlabwiki.Target, error)
	AccessToken(cfg *types.DataSourceConfig) string
}

// RepoWikiModelResolver reads the generation model of a knowledge base. The
// seam keeps this service free of the model repository while letting a round
// use the LLM the knowledge base is already configured with, rather than a
// provider an operator has to configure inside CodeWiki separately.
type RepoWikiModelResolver interface {
	GetModelByID(ctx context.Context, id string) (*types.Model, error)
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
	// SyncLogID fences a user cancellation to this exact round, so a late
	// cancellation request cannot stop a newer run for the same binding.
	SyncLogID string
	// EnsureActive is a durable ownership fence supplied by the caller. It is
	// checked before external work and page writes so a cancellation delivered
	// to another worker replica still stops this run.
	EnsureActive func(context.Context) error
	Progress     func(types.RepoWikiSyncDetail)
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
	models    RepoWikiModelResolver
	// workRoot is the parent of every binding's working copy and staging dir.
	workRoot string
	now      func() time.Time

	mu      sync.Mutex
	running map[string]repoWikiRun
}

type repoWikiRun struct {
	syncLogID string
	cancel    context.CancelCauseFunc
}

// NewRepoWikiSyncService wires the source-code Wiki pipeline. workRoot is
// where per-binding working copies live; it defaults to a temp-dir subfolder
// so a deployment that did not configure one still works. models may be nil,
// which leaves the generator on whatever provider the host has configured.
func NewRepoWikiSyncService(
	wiki repowiki.WikiWriter,
	resolver RepoWikiTargetResolver,
	checkout repowiki.Checkout,
	generator repowiki.Generator,
	models RepoWikiModelResolver,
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
		models:    models,
		workRoot:  workRoot,
		now:       time.Now,
		running:   make(map[string]repoWikiRun),
	}
}

// Sync executes one round. Errors are RepoWikiStageError values so the caller
// records which stage failed; on failure the previously published pages stay
// exactly as they are.
func (s *RepoWikiSyncService) Sync(ctx context.Context, in RepoWikiSyncInput) (output *RepoWikiSyncOutput, syncErr error) {
	if in.DataSource == nil || in.Config == nil {
		return nil, stageError(types.RepoWikiStageConnect, errors.New("data source configuration is missing"))
	}
	ds := in.DataSource
	runCtx, release, acquired := s.acquire(ctx, ds.ID, in.SyncLogID)
	if !acquired {
		return nil, ErrRepoWikiBusy
	}
	defer func() {
		// The API's local cancellation has a distinct cause. A worker shutdown
		// or timeout still returns its original error and remains retryable.
		if errors.Is(context.Cause(runCtx), datasource.ErrSyncCanceled) {
			output = nil
			syncErr = datasource.ErrSyncCanceled
		}
		release()
	}()
	ctx = runCtx
	ensureActive := func() error {
		if in.EnsureActive == nil {
			return nil
		}
		err := in.EnsureActive(ctx)
		if errors.Is(err, datasource.ErrSyncCanceled) {
			// A durable cancellation may be observed by a worker whose queue
			// cancellation signal was lost. Propagate it into the local command
			// context so a running git/CodeWiki process is interrupted as well.
			s.Cancel(ds.ID, in.SyncLogID)
		}
		return err
	}
	if err := ensureActive(); err != nil {
		return nil, err
	}
	detail := types.RepoWikiSyncDetail{Trigger: in.Trigger, Progress: &types.RepoWikiProgress{}}
	report := func(stage, phase string) {
		detail.Stage = stage
		detail.Progress.Phase = phase
		detail.Progress.UpdatedAt = s.now().UTC()
		if in.Progress != nil {
			snapshot := detail
			progress := *detail.Progress
			snapshot.Progress = &progress
			in.Progress(snapshot)
		}
	}
	report(types.RepoWikiStageConnect, "connect")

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
	if err := ensureActive(); err != nil {
		return nil, err
	}

	target, err := s.resolver.ResolveTarget(ctx, in.Config)
	if err != nil {
		return nil, stageError(types.RepoWikiStageConnect, err)
	}

	instructions := wikiGenerationInstructions(in.KnowledgeBase.WikiConfig)
	// The model is part of what the pages were written with, so a knowledge
	// base that switches LLM must regenerate rather than patch pages written
	// by the previous one.
	if err := ensureActive(); err != nil {
		return nil, err
	}
	provider, err := s.resolveProvider(ctx, in.KnowledgeBase)
	if err != nil {
		return nil, stageError(types.RepoWikiStageConnect, err)
	}
	fingerprintBytes := sha256.Sum256([]byte(
		cfg.Fingerprint() + "\n" + instructions + "\n" + provider.Model + "\n" + provider.BaseURL,
	))
	fingerprint := hex.EncodeToString(fingerprintBytes[:16])
	state := repowiki.StateFromCursor(in.Cursor)
	detail.Commit, detail.Project, detail.Ref = target.Commit, target.ProjectPath, target.Ref
	detail.PublishedCommit = state.PublishedCommit
	if err := ensureActive(); err != nil {
		return nil, err
	}

	if state.UpToDate(target.Commit, fingerprint) {
		// Nothing to analyse: the branch head is already published under this
		// configuration and no page is waiting. The round costs one API call.
		detail.Mode = types.RepoWikiModeNone
		detail.Stage = types.RepoWikiStageDone
		report(types.RepoWikiStageDone, "done")
		logger.Infof(ctx, "[RepoWiki] no changes: ds=%s commit=%s", ds.ID, target.ShortCommit)
		return &RepoWikiSyncOutput{
			Detail: detail,
			Cursor: state.ToCursor(s.now().UTC()),
		}, nil
	}

	repoDir, stagingDir, homeDir, err := s.bindingDirs(ds)
	if err != nil {
		return nil, stageError(types.RepoWikiStageFetch, err)
	}
	provider.HomeDir = homeDir

	token := s.resolver.AccessToken(in.Config)
	report(types.RepoWikiStageFetch, "fetch")
	if err := ensureActive(); err != nil {
		return nil, err
	}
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
	if err := ensureActive(); err != nil {
		return nil, err
	}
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
	report(types.RepoWikiStageAnalyze, "preparing")
	logger.Infof(ctx, "[RepoWiki] generating: ds=%s project=%s ref=%s commit=%s mode=%s",
		ds.ID, target.ProjectPath, target.Ref, target.ShortCommit, detail.Mode)
	if err := ensureActive(); err != nil {
		return nil, err
	}

	if err := s.generator.Generate(ctx, repowiki.GenerateRequest{
		RepoDir:      repoDir,
		OutputDir:    stagingDir,
		Provider:     provider,
		Language:     cfg.Language,
		DocType:      gitlabwiki.DefaultDocType,
		ModelID:      cfg.ModelID,
		Instructions: instructions,
		IncludePaths: cfg.IncludePaths,
		ExcludePaths: cfg.ExcludePaths,
		Incremental:  incremental,
		Progress: func(progress repowiki.GenerationProgress) {
			if err := ensureActive(); err != nil {
				return
			}
			detail.Progress.GeneratedPages = progress.GeneratedPages
			detail.Progress.BatchIndex = progress.BatchIndex
			detail.Progress.BatchTotal = progress.BatchTotal
			detail.Progress.BatchesDone = progress.BatchesDone
			detail.Progress.StreamEvents = progress.StreamEvents
			report(types.RepoWikiStageAnalyze, progress.Phase)
		},
	}); err != nil {
		return nil, stageError(types.RepoWikiStageAnalyze,
			errors.New(repowiki.Redact(err, token, provider.APIKey)))
	}

	if err := ensureActive(); err != nil {
		return nil, err
	}
	report(types.RepoWikiStageValidate, "validate")
	artifacts, err := repowiki.LoadArtifacts(stagingDir)
	if err != nil {
		return nil, stageError(types.RepoWikiStageValidate, err)
	}
	detail.Progress.TotalPages = len(artifacts.Pages)
	report(types.RepoWikiStagePublish, "publish")
	if err := ensureActive(); err != nil {
		return nil, err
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
		KeepsStoredPage: wikiKeptStoredPage,
		EnsureActive:    in.EnsureActive,
		Now:             s.now,
		Progress: func(processed, published, total int) {
			detail.Progress.ProcessedPages = processed
			detail.Progress.PublishedPages = published
			detail.Progress.TotalPages = total
			report(types.RepoWikiStagePublish, "publish")
		},
	})
	if err != nil {
		return nil, stageError(types.RepoWikiStagePublish, err)
	}
	if err := ensureActive(); err != nil {
		return nil, err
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
	if detail.Stage == types.RepoWikiStageDone {
		report(types.RepoWikiStageDone, "done")
	}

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

func wikiGenerationInstructions(config *types.WikiConfig) string {
	if config == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if value := strings.TrimSpace(config.ContentInstructions); value != "" {
		parts = append(parts, "Wiki 内容要求："+value)
	}
	if value := strings.TrimSpace(config.ExtractionInstructions); value != "" {
		parts = append(parts, "Wiki 提取重点："+value)
	}
	return strings.Join(parts, "\n\n")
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

// acquire takes the per-binding execution slot (design §5.2) and attaches a
// cancellation cause to it. The scheduler already refuses to start a round
// while a previous one is recorded as running.
func (s *RepoWikiSyncService) acquire(
	parent context.Context,
	dsID string,
	syncLogID string,
) (context.Context, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = make(map[string]repoWikiRun)
	}
	if _, busy := s.running[dsID]; busy {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancelCause(parent)
	s.running[dsID] = repoWikiRun{syncLogID: syncLogID, cancel: cancel}
	release := func() {
		s.mu.Lock()
		current, exists := s.running[dsID]
		if exists && current.syncLogID == syncLogID {
			delete(s.running, dsID)
		}
		s.mu.Unlock()
		cancel(nil)
	}
	return ctx, release, true
}

// Cancel interrupts the in-process worker for exactly one sync log. Queue
// cancellation handles other replicas; this direct signal is what makes Lite
// mode (which has no queue inspector) stop a long-running generator as well.
func (s *RepoWikiSyncService) Cancel(dsID, syncLogID string) bool {
	s.mu.Lock()
	run, found := s.running[dsID]
	s.mu.Unlock()
	if !found || run.syncLogID != syncLogID || run.cancel == nil {
		return false
	}
	run.cancel(datasource.ErrSyncCanceled)
	return true
}

// resolveProvider reads the LLM this knowledge base is configured with and
// turns it into the generator's provider settings. The source-code Wiki model
// takes priority, followed by the Wiki synthesis model and summary model.
//
// A knowledge base without a usable model is not an error: the generator then
// runs on whatever provider the host configured, which is how a deployment
// that prefers a subscription (claude-code / codex) is meant to work. Only the
// model name is reported in that case, so a later model change still
// invalidates the fingerprint.
func (s *RepoWikiSyncService) resolveProvider(
	ctx context.Context, kb *types.KnowledgeBase,
) (repowiki.ProviderConfig, error) {
	if s.models == nil || kb == nil {
		return repowiki.ProviderConfig{}, nil
	}
	modelID := ""
	if kb.WikiConfig != nil {
		modelID = strings.TrimSpace(kb.WikiConfig.RepoWikiModelID)
		if modelID == "" {
			modelID = strings.TrimSpace(kb.WikiConfig.SynthesisModelID)
		}
	}
	if modelID == "" {
		modelID = strings.TrimSpace(kb.SummaryModelID)
	}
	if modelID == "" {
		return repowiki.ProviderConfig{}, nil
	}
	model, err := s.models.GetModelByID(ctx, modelID)
	if err != nil {
		return repowiki.ProviderConfig{}, fmt.Errorf("read the knowledge base generation model: %w", err)
	}
	if model == nil {
		if kb.WikiConfig != nil && strings.TrimSpace(kb.WikiConfig.RepoWikiModelID) != "" {
			return repowiki.ProviderConfig{}, errors.New("the selected source-code Wiki model is unavailable; choose another model in knowledge base settings")
		}
		return repowiki.ProviderConfig{}, nil
	}
	// model.Name is the name the endpoint knows; the row ID means nothing to
	// CodeWiki. A leading slash appears on some gateway-managed rows.
	provider := repowiki.ProviderConfig{
		BaseURL: strings.TrimSpace(model.Parameters.BaseURL),
		APIKey:  strings.TrimSpace(model.Parameters.APIKey),
		Model:   strings.TrimPrefix(strings.TrimSpace(model.Name), "/"),
	}
	if model.Source == types.ModelSourceLocal {
		// Local models use the same Ollama instance as the application.
		// CodeWiki speaks its OpenAI-compatible API rather than /api/chat.
		provider.BaseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("OLLAMA_BASE_URL")), "/")
		if provider.BaseURL == "" {
			provider.BaseURL = "http://localhost:11434"
		}
		provider.BaseURL = strings.TrimSuffix(provider.BaseURL, "/v1") + "/v1"
	}
	if provider.BaseURL == "" || provider.Model == "" {
		return repowiki.ProviderConfig{}, errors.New("the selected source-code Wiki model needs a model name and OpenAI-compatible API URL")
	}
	if provider.APIKey == "" {
		// The OpenAI SDK requires a nonempty value even for keyless local
		// endpoints. This is a placeholder, not an alternative credential.
		provider.APIKey = "not-required"
	}
	return provider, nil
}

// bindingDirs returns the working copy, staging directory and CodeWiki home of
// one binding. They are scoped by workspace and data source so two bindings
// never share a checkout, overwrite each other's artifacts, or overwrite each
// other's generator provider settings.
func (s *RepoWikiSyncService) bindingDirs(ds *types.DataSource) (string, string, string, error) {
	id := sanitizePathSegment(ds.ID)
	if id == "" {
		return "", "", "", errors.New("data source id is required for the working copy")
	}
	base := filepath.Join(s.workRoot, fmt.Sprintf("t%d", ds.TenantID), id)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", "", fmt.Errorf("create working directory: %w", err)
	}
	return filepath.Join(base, "repo"), filepath.Join(base, "staging"), filepath.Join(base, "home"), nil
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

// wikiKeptStoredPage reports the write refusals that leave the stored page in
// place on purpose. ErrWikiWriteDroppedTableRows is the row guard refusing a
// rewrite that drops table rows: the body it refused is what the generator
// produces, so retrying it would fail the same way every round and keep the
// publish cursor from ever advancing.
func wikiKeptStoredPage(err error) bool {
	return errors.Is(err, ErrWikiWriteDroppedTableRows)
}
