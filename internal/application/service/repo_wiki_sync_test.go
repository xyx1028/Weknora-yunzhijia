package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/datasource/connector/gitlabwiki"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
)

// --- test doubles -----------------------------------------------------------

// repoWikiFakeResolver pins a commit without talking to GitLab.
type repoWikiFakeResolver struct {
	commit string
	err    error
	calls  int
}

func (r *repoWikiFakeResolver) ResolveTarget(
	context.Context, *types.DataSourceConfig,
) (*gitlabwiki.Target, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	short := r.commit
	if len(short) > 7 {
		short = short[:7]
	}
	return &gitlabwiki.Target{
		ProjectID:   "42",
		ProjectPath: "platform/harness-go",
		WebURL:      "https://gitlab.example.com/platform/harness-go",
		CloneURL:    "https://gitlab.example.com/platform/harness-go.git",
		Ref:         "main",
		Commit:      r.commit,
		ShortCommit: short,
	}, nil
}

func (r *repoWikiFakeResolver) AccessToken(*types.DataSourceConfig) string { return "secret-token" }

// repoWikiFakeCheckout records the revisions it was asked to materialise and
// writes a source file so generated source links resolve.
type repoWikiFakeCheckout struct {
	commits []string
	err     error
}

func (c *repoWikiFakeCheckout) Prepare(_ context.Context, req repowiki.CheckoutRequest) error {
	if c.err != nil {
		return c.err
	}
	c.commits = append(c.commits, req.Commit)
	if err := os.MkdirAll(filepath.Join(req.Dir, "internal", "scheduler"), 0o755); err != nil {
		return err
	}
	return os.WriteFile(
		filepath.Join(req.Dir, "internal", "scheduler", "scheduler.go"), []byte("package scheduler"), 0o644)
}

// repoWikiFakeGenerator writes artifacts instead of running CodeWiki.
type repoWikiFakeGenerator struct {
	pages        map[string]string
	err          error
	calls        int
	incremental  []bool
	instructions []string
	providers    []repowiki.ProviderConfig
}

func (g *repoWikiFakeGenerator) Generate(_ context.Context, req repowiki.GenerateRequest) error {
	g.calls++
	g.incremental = append(g.incremental, req.Incremental)
	g.instructions = append(g.instructions, req.Instructions)
	g.providers = append(g.providers, req.Provider)
	if g.err != nil {
		return g.err
	}
	for name, body := range g.pages {
		full := filepath.Join(req.OutputDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// repoWikiFakeModels resolves the knowledge base generation model.
type repoWikiFakeModels struct {
	models map[string]*types.Model
	err    error
	asked  []string
}

func (m *repoWikiFakeModels) GetModelByID(_ context.Context, id string) (*types.Model, error) {
	m.asked = append(m.asked, id)
	if m.err != nil {
		return nil, m.err
	}
	return m.models[id], nil
}

// repoWikiFakeWiki is a minimal in-memory wiki writer.
type repoWikiFakeWiki struct {
	mu    sync.Mutex
	pages map[string]*types.WikiPage
}

func newRepoWikiFakeWiki() *repoWikiFakeWiki {
	return &repoWikiFakeWiki{pages: map[string]*types.WikiPage{}}
}

func (f *repoWikiFakeWiki) FindOrCreateFolderPath(
	_ context.Context, _ string, _ uint64, path []string,
) (string, []string, error) {
	return "folder-" + strings.Join(path, "/"), path, nil
}

func (f *repoWikiFakeWiki) GetPageBySlug(_ context.Context, _, slug string) (*types.WikiPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	page, ok := f.pages[slug]
	if !ok {
		return nil, apprepo.ErrWikiPageNotFound
	}
	clone := *page
	return &clone, nil
}

func (f *repoWikiFakeWiki) CreatePage(_ context.Context, page *types.WikiPage) (*types.WikiPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stored := *page
	stored.Version = 1
	f.pages[page.Slug] = &stored
	clone := stored
	return &clone, nil
}

func (f *repoWikiFakeWiki) UpdatePage(_ context.Context, page *types.WikiPage) (*types.WikiPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	existing, ok := f.pages[page.Slug]
	if !ok {
		return nil, apprepo.ErrWikiPageNotFound
	}
	stored := *page
	stored.Version = existing.Version + 1
	f.pages[page.Slug] = &stored
	clone := stored
	return &clone, nil
}

// --- harness ----------------------------------------------------------------

type repoWikiHarness struct {
	svc       *RepoWikiSyncService
	wiki      *repoWikiFakeWiki
	resolver  *repoWikiFakeResolver
	checkout  *repoWikiFakeCheckout
	generator *repoWikiFakeGenerator
	models    *repoWikiFakeModels
	ds        *types.DataSource
	kb        *types.KnowledgeBase
	config    *types.DataSourceConfig
}

func newRepoWikiHarness(t *testing.T) *repoWikiHarness {
	t.Helper()
	wiki := newRepoWikiFakeWiki()
	resolver := &repoWikiFakeResolver{commit: "a13f2c0deadbeef"}
	checkout := &repoWikiFakeCheckout{}
	generator := &repoWikiFakeGenerator{pages: map[string]string{
		repowiki.OverviewFile: "# 系统概览\n\n见 [任务调度](scheduler.md)。",
		"scheduler.md": "# 任务调度\n\n实现见 " +
			"[scheduler.go](internal/scheduler/scheduler.go)。",
		repowiki.ModuleTreeFile: `{"scheduler":{"components":["internal/scheduler/scheduler.go::Run"],"children":{}}}`,
	}}

	models := &repoWikiFakeModels{models: map[string]*types.Model{}}
	svc := NewRepoWikiSyncService(wiki, resolver, checkout, generator, models, t.TempDir())
	svc.now = func() time.Time { return time.Unix(1700000000, 0).UTC() }

	return &repoWikiHarness{
		svc:       svc,
		wiki:      wiki,
		resolver:  resolver,
		checkout:  checkout,
		generator: generator,
		models:    models,
		ds: &types.DataSource{
			ID: "ds-1", TenantID: 7, KnowledgeBaseID: "kb-1",
			Type: types.ConnectorTypeGitLabWiki, Status: types.DataSourceStatusActive,
		},
		kb: repoWikiEnabledKB("kb-1", 7),
		config: &types.DataSourceConfig{
			Type:        types.ConnectorTypeGitLabWiki,
			Credentials: map[string]interface{}{"base_url": "https://gitlab.example.com", "access_token": "secret-token"},
			Settings: map[string]interface{}{
				"project_id": "42", "project_path": "platform/harness-go", "ref": "main",
				"wiki_folder": "harness-go/main",
			},
		},
	}
}

// repoWikiEnabledKB is a knowledge base with the Wiki feature on, which is a
// precondition for publishing generated pages.
func repoWikiEnabledKB(id string, tenantID uint64) *types.KnowledgeBase {
	return &types.KnowledgeBase{
		ID:               id,
		TenantID:         tenantID,
		IndexingStrategy: types.IndexingStrategy{WikiEnabled: true},
	}
}

func (h *repoWikiHarness) run(t *testing.T, cursor *types.SyncCursor, trigger string) *RepoWikiSyncOutput {
	t.Helper()
	out, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Cursor: cursor, Trigger: trigger,
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	return out
}

// --- tests ------------------------------------------------------------------

func TestRepoWikiSyncPublishesFirstRun(t *testing.T) {
	h := newRepoWikiHarness(t)

	out := h.run(t, nil, "manual")

	if out.Detail.Mode != types.RepoWikiModeFull || out.Detail.Stage != types.RepoWikiStageDone {
		t.Fatalf("unexpected run detail: %+v", out.Detail)
	}
	if out.Detail.Commit != "a13f2c0deadbeef" || out.Detail.PublishedCommit != "a13f2c0deadbeef" {
		t.Fatalf("published commit must advance after a clean run: %+v", out.Detail)
	}
	if out.Detail.Trigger != "manual" || out.Detail.Project != "platform/harness-go" || out.Detail.Ref != "main" {
		t.Fatalf("run detail must record the trigger and target: %+v", out.Detail)
	}
	if out.Result.Total != 2 || out.Result.Created != 2 {
		t.Fatalf("expected two created pages, got %+v", out.Result)
	}
	if len(h.checkout.commits) != 1 || h.checkout.commits[0] != "a13f2c0deadbeef" {
		t.Fatalf("checkout must materialise the pinned commit, got %v", h.checkout.commits)
	}

	overview := h.wiki.pages[repowiki.PageSlug("ds-1", repowiki.OverviewFile)]
	scheduler := h.wiki.pages[repowiki.PageSlug("ds-1", "scheduler.md")]
	if overview == nil || scheduler == nil {
		t.Fatalf("both pages must be published, have %d", len(h.wiki.pages))
	}
	if overview.FolderID != "folder-harness-go/main" {
		t.Errorf("pages must land under the configured directory, got %q", overview.FolderID)
	}
	if !strings.Contains(overview.Content, "[["+scheduler.Slug+"|任务调度]]") {
		t.Errorf("inter-page link not rewritten:\n%s", overview.Content)
	}
	if !strings.Contains(scheduler.Content, "/-/blob/a13f2c0deadbeef/internal/scheduler/scheduler.go") {
		t.Errorf("source link must be pinned to the analysed commit:\n%s", scheduler.Content)
	}

	state := repowiki.StateFromCursor(out.Cursor)
	if state.PublishedCommit != "a13f2c0deadbeef" || state.GeneratedCommit != "a13f2c0deadbeef" {
		t.Errorf("cursor must record the analysed commit: %+v", state)
	}
	if state.Fingerprint == "" || len(state.Pending) != 0 {
		t.Errorf("cursor must record the configuration fingerprint and no pending pages: %+v", state)
	}
}

func TestRepoWikiSyncSkipsUnchangedCommit(t *testing.T) {
	h := newRepoWikiHarness(t)
	first := h.run(t, nil, "manual")
	generations := h.generator.calls

	second := h.run(t, first.Cursor, "schedule")

	if second.Detail.Mode != types.RepoWikiModeNone {
		t.Fatalf("an unchanged branch must report no work, got %+v", second.Detail)
	}
	if h.generator.calls != generations {
		t.Fatalf("no generation may run for an unchanged commit (calls %d -> %d)",
			generations, h.generator.calls)
	}
	if len(h.checkout.commits) != 1 {
		t.Fatalf("no checkout may run for an unchanged commit, got %v", h.checkout.commits)
	}
	if second.Result.Total != 0 || second.Result.Updated != 0 {
		t.Fatalf("an unchanged round must not touch pages: %+v", second.Result)
	}
	if got := len(h.wiki.pages); got != 2 {
		t.Fatalf("page count must stay stable, got %d", got)
	}
}

func TestRepoWikiSyncUsesKnowledgeBaseWikiInstructions(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.kb.WikiConfig = &types.WikiConfig{
		ContentInstructions:    "说明模块职责",
		ExtractionInstructions: "重点识别服务依赖",
	}
	first := h.run(t, nil, "manual")
	if got := h.generator.instructions[0]; !strings.Contains(got, "说明模块职责") || !strings.Contains(got, "重点识别服务依赖") {
		t.Fatalf("generation did not receive knowledge-base rules: %q", got)
	}
	h.kb.WikiConfig.ExtractionInstructions = "重点识别接口和数据流"
	second := h.run(t, first.Cursor, "manual")
	if second.Detail.Mode != types.RepoWikiModeFull || h.generator.calls != 2 {
		t.Fatalf("changing the knowledge-base rules must regenerate unchanged source, detail=%+v calls=%d", second.Detail, h.generator.calls)
	}
	if got := h.generator.instructions[1]; !strings.Contains(got, "重点识别接口和数据流") {
		t.Fatalf("generation did not receive updated rules: %q", got)
	}
}

func TestRepoWikiSyncUpdatesAffectedPagesOnNewCommit(t *testing.T) {
	h := newRepoWikiHarness(t)
	first := h.run(t, nil, "manual")
	overviewVersion := h.wiki.pages[repowiki.PageSlug("ds-1", repowiki.OverviewFile)].Version

	// A new commit that only changed the scheduler module.
	h.resolver.commit = "b72d610cafe"
	h.generator.pages["scheduler.md"] += "\n\n新增：重试策略。"

	second := h.run(t, first.Cursor, "schedule")

	if second.Detail.Mode != types.RepoWikiModeIncremental {
		t.Fatalf("a follow-up round with unchanged settings should update incrementally: %+v", second.Detail)
	}
	if len(h.generator.incremental) != 2 || !h.generator.incremental[1] {
		t.Fatalf("generator should have been asked for an incremental update: %v", h.generator.incremental)
	}
	if second.Result.Updated != 1 || second.Result.Skipped != 1 {
		t.Fatalf("only the changed module should be rewritten: %+v", second.Result)
	}
	scheduler := h.wiki.pages[repowiki.PageSlug("ds-1", "scheduler.md")]
	if !strings.Contains(scheduler.Content, "重试策略") {
		t.Errorf("updated module body not published:\n%s", scheduler.Content)
	}
	if got := h.wiki.pages[repowiki.PageSlug("ds-1", repowiki.OverviewFile)].Version; got != overviewVersion {
		t.Errorf("untouched page version moved from %d to %d", overviewVersion, got)
	}
	if repowiki.StateFromCursor(second.Cursor).PublishedCommit != "b72d610cafe" {
		t.Errorf("published commit must advance to the new revision")
	}
}

func TestRepoWikiSyncRegeneratesWhenConfigurationChanges(t *testing.T) {
	h := newRepoWikiHarness(t)
	first := h.run(t, nil, "manual")

	// Narrowing the analysis scope changes the fingerprint.
	h.config.Settings["include_paths"] = "internal"
	h.resolver.commit = "b72d610cafe"

	second := h.run(t, first.Cursor, "manual")

	if second.Detail.Mode != types.RepoWikiModeFull {
		t.Fatalf("a changed configuration must force a full generation: %+v", second.Detail)
	}
	if len(h.generator.incremental) != 2 || h.generator.incremental[1] {
		t.Fatalf("second generation must not be incremental: %v", h.generator.incremental)
	}
}

func TestRepoWikiSyncReportsStageOnFailure(t *testing.T) {
	cases := map[string]struct {
		arrange func(*repoWikiHarness)
		stage   string
	}{
		"connect": {
			arrange: func(h *repoWikiHarness) { h.resolver.err = errors.New("401 unauthorized") },
			stage:   types.RepoWikiStageConnect,
		},
		"fetch": {
			arrange: func(h *repoWikiHarness) { h.checkout.err = errors.New("remote hung up") },
			stage:   types.RepoWikiStageFetch,
		},
		"analyze": {
			arrange: func(h *repoWikiHarness) { h.generator.err = errors.New("model rejected") },
			stage:   types.RepoWikiStageAnalyze,
		},
		"validate": {
			arrange: func(h *repoWikiHarness) { h.generator.pages = map[string]string{"modules/a.md": "# A"} },
			stage:   types.RepoWikiStageValidate,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newRepoWikiHarness(t)
			tc.arrange(h)

			_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
				DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
			})
			if err == nil {
				t.Fatal("expected the round to fail")
			}
			if got := RepoWikiStageOf(err); got != tc.stage {
				t.Fatalf("stage = %q, want %q (err: %v)", got, tc.stage, err)
			}
			if len(h.wiki.pages) != 0 {
				t.Fatalf("a failed round must not publish anything, got %d pages", len(h.wiki.pages))
			}
		})
	}
}

func TestRepoWikiSyncRedactsTokenFromErrors(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.checkout.err = errors.New("fatal: https://oauth2:secret-token@gitlab.example.com/p.git not found")

	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	})
	if err == nil {
		t.Fatal("expected a fetch failure")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("the access token must not appear in the error: %v", err)
	}
}

func TestRepoWikiSyncRequiresWikiEnabledKnowledgeBase(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.kb = &types.KnowledgeBase{ID: "kb-1", TenantID: 7}

	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	})
	if err == nil || !strings.Contains(err.Error(), "Wiki") {
		t.Fatalf("a knowledge base without Wiki must be refused, got %v", err)
	}
	if h.resolver.calls != 0 {
		t.Errorf("the refusal must happen before any GitLab call")
	}
}

func TestRepoWikiSyncRunsOneRoundPerBinding(t *testing.T) {
	h := newRepoWikiHarness(t)
	release := make(chan struct{})
	blocking := &blockingGenerator{inner: h.generator, started: make(chan struct{}), release: release}
	h.svc.generator = blocking

	done := make(chan error, 1)
	go func() {
		_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
			DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "schedule",
		})
		done <- err
	}()
	<-blocking.started

	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	})
	if !errors.Is(err, ErrRepoWikiBusy) {
		t.Fatalf("a second round for the same binding must be refused, got %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the first round should still succeed: %v", err)
	}
}

// blockingGenerator holds a generation open so a second round observes the
// binding as busy.
type blockingGenerator struct {
	inner   repowiki.Generator
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *blockingGenerator) Generate(ctx context.Context, req repowiki.GenerateRequest) error {
	g.once.Do(func() { close(g.started) })
	<-g.release
	return g.inner.Generate(ctx, req)
}

// The generator must run on the LLM the knowledge base is configured with, so
// an operator never configures a provider inside CodeWiki separately. The Wiki
// synthesis model wins over the summary model, matching the knowledge base's
// own fallback order.
func TestRepoWikiSyncUsesKnowledgeBaseModel(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.models.models["m-summary"] = &types.Model{
		ID: "m-summary", Name: "/Kimi-K3",
		Parameters: types.ModelParameters{BaseURL: "https://llm.example.com/v1", APIKey: "model-key"},
	}
	h.models.models["m-wiki"] = &types.Model{
		ID: "m-wiki", Name: "claude-sonnet-4",
		Parameters: types.ModelParameters{BaseURL: "https://wiki-llm.example.com/v1", APIKey: "wiki-key"},
	}
	h.kb.SummaryModelID = "m-summary"

	first := h.run(t, nil, "manual")
	got := h.generator.providers[0]
	// The row name reaches CodeWiki, not the row ID, and a gateway's leading
	// slash is stripped because the endpoint does not expect it.
	if got.Model != "Kimi-K3" || got.BaseURL != "https://llm.example.com/v1" || got.APIKey != "model-key" {
		t.Fatalf("summary model was not handed to the generator: %+v", got)
	}
	if !got.Configured() {
		t.Fatalf("provider must be complete enough to configure CodeWiki: %+v", got)
	}
	if !strings.HasPrefix(got.HomeDir, h.svc.workRoot) {
		t.Fatalf("CodeWiki home must live under the work root, got %q", got.HomeDir)
	}

	h.kb.WikiConfig = &types.WikiConfig{SynthesisModelID: "m-wiki"}
	second := h.run(t, first.Cursor, "manual")
	if second.Detail.Mode != types.RepoWikiModeFull || h.generator.calls != 2 {
		t.Fatalf("switching the model must regenerate unchanged source, detail=%+v calls=%d",
			second.Detail, h.generator.calls)
	}
	if got := h.generator.providers[1]; got.Model != "claude-sonnet-4" || got.APIKey != "wiki-key" {
		t.Fatalf("the Wiki synthesis model must win over the summary model: %+v", got)
	}
	h.models.models["m-code"] = &types.Model{
		ID: "m-code", Name: "code-model",
		Parameters: types.ModelParameters{BaseURL: "https://code-llm.example/v1", APIKey: "code-key"},
	}
	h.kb.WikiConfig.RepoWikiModelID = "m-code"
	third := h.run(t, second.Cursor, "manual")
	if third.Detail.Mode != types.RepoWikiModeFull || h.generator.calls != 3 {
		t.Fatal("selecting the dedicated model must regenerate unchanged code")
	}
	if got := h.generator.providers[2]; got.Model != "code-model" || got.APIKey != "code-key" {
		t.Fatalf("dedicated source-code model must take priority: %+v", got)
	}
	if h.kb.WikiConfig.SynthesisModelID != "m-wiki" || h.kb.SummaryModelID != "m-summary" {
		t.Fatal("source-code model must not change other model settings")
	}
	h.kb.WikiConfig.RepoWikiModelID = ""
	fourth := h.run(t, third.Cursor, "manual")
	if fourth.Detail.Mode != types.RepoWikiModeFull || h.generator.providers[3].Model != "claude-sonnet-4" {
		t.Fatal("clearing the source-code model must restore the Wiki model fallback")
	}
}

// A knowledge base with no model configured is not a failure: the generator
// then runs on whatever provider the host set up, which is how subscription
// mode (claude-code / codex) is meant to work.
func TestRepoWikiSyncWithoutKnowledgeBaseModel(t *testing.T) {
	h := newRepoWikiHarness(t)
	if _, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if got := h.generator.providers[0]; got.Configured() {
		t.Fatalf("no model configured must leave the provider unset: %+v", got)
	}
}

func TestRepoWikiSyncReportsUnreadableModel(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.kb.SummaryModelID = "m-missing"
	h.models.err = errors.New("model store unavailable")
	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	})
	if err == nil || RepoWikiStageOf(err) != types.RepoWikiStageConnect {
		t.Fatalf("an unreadable model must fail at the connect stage, got %v", err)
	}
	if h.generator.calls != 0 {
		t.Fatalf("generation must not start without a resolved model, calls=%d", h.generator.calls)
	}
}

// The API key reaches CodeWiki as a command argument, so a failure can echo it
// back. It must not survive into the sync record.
func TestRepoWikiSyncRedactsModelKeyFromErrors(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.models.models["m-1"] = &types.Model{
		ID: "m-1", Name: "gpt-5",
		Parameters: types.ModelParameters{BaseURL: "https://llm.example.com/v1", APIKey: "model-key"},
	}
	h.kb.SummaryModelID = "m-1"
	h.generator.err = errors.New("codewiki config set: --api-key model-key rejected")
	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual",
	})
	if err == nil {
		t.Fatal("expected the generation failure to surface")
	}
	if strings.Contains(err.Error(), "model-key") {
		t.Fatalf("the model API key leaked into the error: %v", err)
	}
}

func TestRepoWikiMissingDedicatedModelDoesNotUseHostDefault(t *testing.T) {
	h := newRepoWikiHarness(t)
	h.kb.WikiConfig = &types.WikiConfig{RepoWikiModelID: "missing"}
	_, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config, Trigger: "manual"})
	if err == nil || !strings.Contains(err.Error(), "selected source-code Wiki model") {
		t.Fatalf("expected actionable error, got %v", err)
	}
	if h.generator.calls != 0 {
		t.Fatal("must not generate with a different model")
	}
}

func TestRepoWikiLocalModelUsesApplicationOllamaEndpoint(t *testing.T) {
	t.Setenv("OLLAMA_BASE_URL", "http://127.0.0.1:11434/")
	h := newRepoWikiHarness(t)
	h.kb.WikiConfig = &types.WikiConfig{RepoWikiModelID: "local-qwen"}
	h.models.models["local-qwen"] = &types.Model{ID: "local-qwen", Name: "qwen3:8b", Source: types.ModelSourceLocal}
	h.run(t, nil, "manual")
	got := h.generator.providers[0]
	if got.Model != "qwen3:8b" || got.BaseURL != "http://127.0.0.1:11434/v1" || !got.Configured() {
		t.Fatalf("local model did not reach CodeWiki: model=%s URL=%s configured=%v", got.Model, got.BaseURL, got.Configured())
	}
}
