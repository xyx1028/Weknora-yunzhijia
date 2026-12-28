package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/gitlabwiki"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
)

// repoWikiProcessHarness drives ProcessSync for a gitlab_wiki data source with
// the repositories stubbed, so the test covers the routing and the persisted
// sync record, not the database.
type repoWikiProcessHarness struct {
	svc  *DataSourceService
	sync *repoWikiHarness
	logs *processSyncSyncLogRepo
	// rounds counts executed rounds so each one gets its own sync log, the
	// way the handler and the scheduler create one per trigger.
	rounds int
}

type progressTestGenerator struct {
	inner repowiki.Generator
	check func()
}

func (g progressTestGenerator) Generate(ctx context.Context, req repowiki.GenerateRequest) error {
	req.Progress(repowiki.GenerationProgress{Phase: "module_clustering"})
	g.check()
	if err := g.inner.Generate(ctx, req); err != nil {
		return err
	}
	req.Progress(repowiki.GenerationProgress{Phase: "page_generation", GeneratedPages: 2})
	return nil
}

func TestRepoWikiProgressIsSavedBeforePublishing(t *testing.T) {
	h := newRepoWikiProcessHarness(t)
	h.sync.svc.generator = progressTestGenerator{inner: h.sync.svc.generator, check: func() {
		log := h.logs.logs["log-1"]
		detail := repoWikiDetail(t, log)
		if log.Status != types.SyncLogStatusRunning || detail.Progress.Phase != "module_clustering" {
			t.Fatalf("live progress was not persisted: %+v", detail)
		}
		if len(h.sync.wiki.pages) != 0 {
			t.Fatal("pages published before generation and validation")
		}
	}}
	log, err := h.run(t, "manual")
	if err != nil {
		t.Fatal(err)
	}
	detail := repoWikiDetail(t, log)
	if detail.Progress == nil || detail.Progress.GeneratedPages != 2 || detail.Progress.PublishedPages != 2 ||
		detail.Progress.ProcessedPages != 2 || detail.Progress.TotalPages != 2 || detail.Progress.Phase != "done" {
		t.Fatalf("final progress mismatch: %+v", detail.Progress)
	}
}

func newRepoWikiProcessHarness(t *testing.T) *repoWikiProcessHarness {
	t.Helper()
	inner := newRepoWikiHarness(t)

	config, err := (&types.DataSourceConfig{
		Type:        types.ConnectorTypeGitLabWiki,
		Credentials: inner.config.Credentials,
		Settings:    inner.config.Settings,
	}).ToJSON()
	if err != nil {
		t.Fatalf("encode config: %v", err)
	}
	inner.ds.Config = config

	registry := datasource.NewConnectorRegistry()
	if err := registry.Register(gitlabwiki.NewConnector()); err != nil {
		t.Fatalf("register connector: %v", err)
	}

	logs := &processSyncSyncLogRepo{logs: map[string]*types.SyncLog{}}

	return &repoWikiProcessHarness{
		svc: &DataSourceService{
			dsRepo:            newKBDeleteDSRepo(inner.ds.KnowledgeBaseID, inner.ds),
			syncLogRepo:       logs,
			kbService:         &processSyncKBService{kb: inner.kb},
			connectorRegistry: registry,
			repoWikiSync:      inner.svc,
		},
		sync: inner,
		logs: logs,
	}
}

func (h *repoWikiProcessHarness) run(t *testing.T, trigger string) (*types.SyncLog, error) {
	t.Helper()
	h.rounds++
	syncLogID := fmt.Sprintf("log-%d", h.rounds)
	h.logs.logs[syncLogID] = &types.SyncLog{
		ID:           syncLogID,
		DataSourceID: h.sync.ds.ID,
		TenantID:     h.sync.ds.TenantID,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}
	payload, err := json.Marshal(types.DataSourceSyncPayload{
		DataSourceID: h.sync.ds.ID,
		TenantID:     h.sync.ds.TenantID,
		SyncLogID:    syncLogID,
		Trigger:      trigger,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	err = h.svc.ProcessSync(context.Background(), asynq.NewTask(types.TypeDataSourceSync, payload))
	log := h.logs.logs[syncLogID]
	if log == nil {
		t.Fatal("sync log missing")
	}
	return log, err
}

// repoWikiDetail reads the run detail persisted in the sync log result.
func repoWikiDetail(t *testing.T, log *types.SyncLog) types.RepoWikiSyncDetail {
	t.Helper()
	result, err := log.ParseResult()
	if err != nil {
		t.Fatalf("parse sync result: %v", err)
	}
	if result == nil || result.RepoWiki == nil {
		t.Fatalf("sync log carries no source-code Wiki detail: %s", string(log.Result))
	}
	return *result.RepoWiki
}

func TestProcessSyncRoutesGitLabWikiToPublishing(t *testing.T) {
	h := newRepoWikiProcessHarness(t)

	log, err := h.run(t, "manual")
	if err != nil {
		t.Fatalf("ProcessSync: %v", err)
	}
	if log.Status != types.SyncLogStatusSuccess {
		t.Fatalf("sync log status = %q (%s)", log.Status, log.ErrorMessage)
	}
	if log.ItemsCreated != 2 || log.ItemsTotal != 2 {
		t.Fatalf("sync log counters = total %d created %d", log.ItemsTotal, log.ItemsCreated)
	}
	if len(h.sync.wiki.pages) != 2 {
		t.Fatalf("expected two published wiki pages, got %d", len(h.sync.wiki.pages))
	}

	detail := repoWikiDetail(t, log)
	if detail.Trigger != "manual" || detail.Mode != types.RepoWikiModeFull ||
		detail.Stage != types.RepoWikiStageDone {
		t.Fatalf("unexpected run detail: %+v", detail)
	}
	if detail.Commit != "a13f2c0deadbeef" || detail.PublishedCommit != "a13f2c0deadbeef" {
		t.Fatalf("run detail must record the analysed commit: %+v", detail)
	}

	// The cursor is persisted on the data source so the next round can tell
	// "already published" from "new commit".
	state := repowiki.StateFromCursor(mustParseCursor(t, h.sync.ds))
	if state.PublishedCommit != "a13f2c0deadbeef" {
		t.Fatalf("data source cursor not updated: %+v", state)
	}
	if h.sync.ds.LastSyncAt == nil {
		t.Fatal("last_sync_at must be set after a completed round")
	}
	if h.sync.ds.Status != types.DataSourceStatusActive || h.sync.ds.ErrorMessage != "" {
		t.Fatalf("a successful round must clear the error state: %s / %s",
			h.sync.ds.Status, h.sync.ds.ErrorMessage)
	}
}

func TestProcessSyncGitLabWikiReportsNoChanges(t *testing.T) {
	h := newRepoWikiProcessHarness(t)
	if _, err := h.run(t, "manual"); err != nil {
		t.Fatalf("first round: %v", err)
	}
	generations := h.sync.generator.calls

	log, err := h.run(t, "schedule")
	if err != nil {
		t.Fatalf("second round: %v", err)
	}
	if log.Status != types.SyncLogStatusSuccess || log.ItemsTotal != 0 {
		t.Fatalf("an unchanged commit must record an empty successful round: %+v", log)
	}
	if detail := repoWikiDetail(t, log); detail.Mode != types.RepoWikiModeNone {
		t.Fatalf("unchanged round must report mode none: %+v", detail)
	}
	if h.sync.generator.calls != generations {
		t.Fatalf("no generation may run for an unchanged commit")
	}
}

func TestProcessSyncGitLabWikiRecordsFailureStage(t *testing.T) {
	h := newRepoWikiProcessHarness(t)
	h.sync.generator.err = errRepoWikiTestModel

	log, err := h.run(t, "manual")
	if err == nil {
		t.Fatal("a failed generation must surface to the task runner for retry")
	}
	if log.Status != types.SyncLogStatusFailed {
		t.Fatalf("sync log status = %q", log.Status)
	}
	if !strings.Contains(log.ErrorMessage, types.RepoWikiStageAnalyze) {
		t.Fatalf("the failing stage must be readable: %q", log.ErrorMessage)
	}
	if detail := repoWikiDetail(t, log); detail.Stage != types.RepoWikiStageAnalyze {
		t.Fatalf("run detail stage = %q", detail.Stage)
	}
	if len(h.sync.wiki.pages) != 0 {
		t.Fatalf("a failed round must leave the wiki untouched, got %d pages", len(h.sync.wiki.pages))
	}
	if h.sync.ds.Status != types.DataSourceStatusError {
		t.Fatalf("the data source must be marked as failing, got %q", h.sync.ds.Status)
	}
	if len(h.sync.ds.LastSyncCursor) != 0 {
		t.Fatalf("a failed round must not advance the cursor: %s", string(h.sync.ds.LastSyncCursor))
	}
}

func TestProcessSyncGitLabWikiNotConfigured(t *testing.T) {
	h := newRepoWikiProcessHarness(t)
	h.svc.repoWikiSync = nil

	log, err := h.run(t, "manual")
	if err == nil {
		t.Fatal("expected an error when the pipeline is not wired")
	}
	if log.Status != types.SyncLogStatusFailed || !strings.Contains(log.ErrorMessage, "not available") {
		t.Fatalf("unexpected sync log: %q / %q", log.Status, log.ErrorMessage)
	}
}

func mustParseCursor(t *testing.T, ds *types.DataSource) *types.SyncCursor {
	t.Helper()
	cursor, err := ds.ParseSyncCursor()
	if err != nil {
		t.Fatalf("parse cursor: %v", err)
	}
	return cursor
}

// errRepoWikiTestModel stands in for a generation model failure.
var errRepoWikiTestModel = &repoWikiTestError{"model rejected the request"}

type repoWikiTestError struct{ message string }

func (e *repoWikiTestError) Error() string { return e.message }

func TestRepoWikiRetriesStayRunningUntilFinalFailure(t *testing.T) {
	h := newRepoWikiProcessHarness(t)
	h.sync.generator.err = errRepoWikiTestModel
	log := &types.SyncLog{ID: "retry-log", DataSourceID: h.sync.ds.ID, TenantID: h.sync.ds.TenantID, Status: types.SyncLogStatusRunning, StartedAt: time.Now().UTC()}
	h.logs.logs[log.ID] = log
	payload, _ := json.Marshal(types.DataSourceSyncPayload{DataSourceID: h.sync.ds.ID, TenantID: h.sync.ds.TenantID, SyncLogID: log.ID, Trigger: "manual"})
	task := asynq.NewTask(types.TypeDataSourceSync, payload)
	for attempt := 0; attempt < 2; attempt++ {
		ctx := types.WithTaskRetryMetadata(context.Background(), attempt, 2)
		if err := h.svc.ProcessSync(ctx, task); err == nil {
			t.Fatal("expected retryable failure")
		}
		current := h.logs.logs[log.ID]
		if current.Status != types.SyncLogStatusRunning || current.FinishedAt != nil {
			t.Fatalf("attempt prematurely ended: %+v", current)
		}
		if detail := repoWikiDetail(t, current); detail.Progress == nil || detail.Progress.Phase != "retry_wait" {
			t.Fatalf("missing retry progress: %+v", detail)
		}
	}
	if err := h.svc.ProcessSync(types.WithTaskRetryMetadata(context.Background(), 2, 2), task); err == nil {
		t.Fatal("expected final failure")
	}
	if h.logs.logs[log.ID].Status != types.SyncLogStatusFailed || h.logs.logs[log.ID].FinishedAt == nil {
		t.Fatal("final failure was not persisted")
	}
}
