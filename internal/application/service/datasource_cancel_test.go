package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/gitlabwiki"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type cancelSyncLogRepo struct {
	log       *types.SyncLog
	updateErr error
	updates   int
}

func (r *cancelSyncLogRepo) Create(context.Context, *types.SyncLog) error { return nil }
func (r *cancelSyncLogRepo) ClaimRunning(_ context.Context, log *types.SyncLog) (*types.SyncLog, bool, error) {
	if r.log != nil && r.log.DataSourceID == log.DataSourceID && r.log.Status == types.SyncLogStatusRunning {
		return r.log, false, nil
	}
	if log.ID == "" {
		log.ID = "claimed-log"
	}
	r.log = log
	return nil, true, nil
}
func (r *cancelSyncLogRepo) ResumeRunning(_ context.Context, syncLogID string) (bool, error) {
	if r.log == nil || r.log.ID != syncLogID {
		return false, datasource.ErrSyncLogNotFound
	}
	if r.log.Status == types.SyncLogStatusCanceled {
		return false, datasource.ErrSyncCanceled
	}
	r.log.Status = types.SyncLogStatusRunning
	r.log.FinishedAt = nil
	r.log.ErrorMessage = ""
	return true, nil
}
func (r *cancelSyncLogRepo) FindByID(_ context.Context, id string) (*types.SyncLog, error) {
	if r.log != nil && r.log.ID == id {
		return r.log, nil
	}
	return nil, datasource.ErrSyncLogNotFound
}
func (r *cancelSyncLogRepo) FindByDataSource(context.Context, string, int, int) ([]*types.SyncLog, error) {
	return nil, nil
}
func (r *cancelSyncLogRepo) FindLatest(_ context.Context, dsID string) (*types.SyncLog, error) {
	if r.log != nil && r.log.DataSourceID == dsID {
		return r.log, nil
	}
	return nil, nil
}
func (r *cancelSyncLogRepo) HasRunningSync(context.Context, string) (bool, error) { return false, nil }
func (r *cancelSyncLogRepo) Update(context.Context, *types.SyncLog) error {
	r.updates++
	return r.updateErr
}
func (r *cancelSyncLogRepo) UpdateResult(context.Context, *types.SyncLog) error { return nil }
func (r *cancelSyncLogRepo) CancelPendingByDataSource(context.Context, string) error {
	return nil
}
func (r *cancelSyncLogRepo) CleanupOldLogs(context.Context, int) error { return nil }
func (r *cancelSyncLogRepo) CancelRunning(_ context.Context, syncLogID string) (bool, error) {
	if r.log == nil || r.log.ID != syncLogID || r.log.Status != types.SyncLogStatusRunning {
		return false, nil
	}
	now := time.Now().UTC()
	r.log.Status = types.SyncLogStatusCanceled
	r.log.FinishedAt = &now
	r.log.ErrorMessage = ""
	return true, nil
}

var _ interfaces.SyncLogRepository = (*cancelSyncLogRepo)(nil)
var _ interfaces.SyncLogCancellationRepository = (*cancelSyncLogRepo)(nil)

type cancelSyncTaskInspector struct {
	interfaces.TaskInspector
	dataSourceID string
	syncLogID    string
	calls        int
}

func (i *cancelSyncTaskInspector) CancelTasksForDataSourceSync(
	_ context.Context,
	dataSourceID string,
	syncLogID string,
) (int, int, error) {
	i.calls++
	i.dataSourceID = dataSourceID
	i.syncLogID = syncLogID
	return 1, 1, nil
}

var _ interfaces.DataSourceSyncTaskCanceller = (*cancelSyncTaskInspector)(nil)

type claimedSyncLogRepo struct {
	*cancelSyncLogRepo
	existing *types.SyncLog
	claimed  bool
	claims   int
}

func (r *claimedSyncLogRepo) ClaimRunning(context.Context, *types.SyncLog) (*types.SyncLog, bool, error) {
	r.claims++
	return r.existing, r.claimed, nil
}

type countingSyncEnqueuer struct {
	mu    sync.Mutex
	calls int
}

func (e *countingSyncEnqueuer) Enqueue(*asynq.Task, ...asynq.Option) (*asynq.TaskInfo, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	return &asynq.TaskInfo{ID: "enqueued"}, nil
}

func (e *countingSyncEnqueuer) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type cancelThenFailEnqueuer struct {
	canceller interfaces.SyncLogCancellationRepository
}

func (e *cancelThenFailEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	var payload types.DataSourceSyncPayload
	if err := json.Unmarshal(task.Payload(), &payload); err != nil {
		return nil, err
	}
	if _, err := e.canceller.CancelRunning(context.Background(), payload.SyncLogID); err != nil {
		return nil, err
	}
	return nil, errors.New("queue unavailable")
}

func TestManualSyncReusesAtomicallyClaimedRound(t *testing.T) {
	ds := &types.DataSource{
		ID:              "source",
		TenantID:        7,
		KnowledgeBaseID: "kb",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}
	existing := &types.SyncLog{ID: "running-log", DataSourceID: ds.ID, Status: types.SyncLogStatusRunning}
	logs := &claimedSyncLogRepo{
		cancelSyncLogRepo: &cancelSyncLogRepo{log: existing},
		existing:          existing,
	}
	enqueuer := &countingSyncEnqueuer{}
	svc := &DataSourceService{
		dsRepo:       newKBDeleteDSRepo(ds.KnowledgeBaseID, ds),
		syncLogRepo:  logs,
		taskEnqueuer: enqueuer,
	}

	got, err := svc.ManualSync(context.Background(), ds.ID)
	require.NoError(t, err)
	require.Equal(t, existing.ID, got.ID)
	require.Equal(t, 1, logs.claims)
	require.Zero(t, enqueuer.count())
}

func TestManualSyncCanceledEnqueueFailureDoesNotMarkSourceErrored(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}, &types.SyncLog{}))
	dsRepo := apprepo.NewDataSourceRepository(db)
	logRepo := apprepo.NewSyncLogRepository(db)
	ds := &types.DataSource{
		ID:              "source",
		TenantID:        7,
		KnowledgeBaseID: "kb",
		Name:            "GitLab Wiki",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}
	require.NoError(t, dsRepo.Create(ctx, ds))
	canceller, ok := logRepo.(interfaces.SyncLogCancellationRepository)
	require.True(t, ok)
	svc := &DataSourceService{
		dsRepo:       dsRepo,
		syncLogRepo:  logRepo,
		taskEnqueuer: &cancelThenFailEnqueuer{canceller: canceller},
	}

	log, err := svc.ManualSync(ctx, ds.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, log.Status)

	saved, err := dsRepo.FindByID(ctx, ds.ID)
	require.NoError(t, err)
	require.Equal(t, types.DataSourceStatusActive, saved.Status)
	require.Empty(t, saved.ErrorMessage)
}

type concurrentClaimSyncLogRepo struct {
	*cancelSyncLogRepo
	mu      sync.Mutex
	running *types.SyncLog
}

func (r *concurrentClaimSyncLogRepo) ClaimRunning(_ context.Context, log *types.SyncLog) (*types.SyncLog, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running != nil {
		return r.running, false, nil
	}
	log.ID = "claimed-log"
	r.running = log
	return nil, true, nil
}

func TestManualSyncConcurrentClaimsEnqueueOneRound(t *testing.T) {
	ds := &types.DataSource{
		ID:              "source",
		TenantID:        7,
		KnowledgeBaseID: "kb",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}
	logs := &concurrentClaimSyncLogRepo{cancelSyncLogRepo: &cancelSyncLogRepo{}}
	enqueuer := &countingSyncEnqueuer{}
	svc := &DataSourceService{
		dsRepo:       newKBDeleteDSRepo(ds.KnowledgeBaseID, ds),
		syncLogRepo:  logs,
		taskEnqueuer: enqueuer,
	}

	type result struct {
		log *types.SyncLog
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			log, err := svc.ManualSync(context.Background(), ds.ID)
			results <- result{log: log, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.Equal(t, "claimed-log", first.log.ID)
	require.Equal(t, first.log.ID, second.log.ID)
	require.Equal(t, 1, enqueuer.count())
}

type supersededRetryLogRepo struct{ *cancelSyncLogRepo }

func (r *supersededRetryLogRepo) ResumeRunning(context.Context, string) (bool, error) {
	return false, nil
}

func TestProcessRepoWikiSyncCancelsSupersededRetry(t *testing.T) {
	ds := &types.DataSource{ID: "source", TenantID: 7, KnowledgeBaseID: "kb"}
	log := &types.SyncLog{
		ID:           "retry-log",
		DataSourceID: ds.ID,
		TenantID:     ds.TenantID,
		Status:       types.SyncLogStatusFailed,
		StartedAt:    time.Now().UTC(),
	}
	logs := &supersededRetryLogRepo{cancelSyncLogRepo: &cancelSyncLogRepo{log: log}}
	svc := &DataSourceService{syncLogRepo: logs}

	err := svc.processRepoWikiSync(context.Background(), ds, nil, log, nil, types.DataSourceSyncPayload{}, false)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, log.Status)
	require.Equal(t, ErrRepoWikiBusy.Error(), log.ErrorMessage)
}

func TestCancelSyncStopsOnlyTheCurrentRepoWikiRound(t *testing.T) {
	ds := &types.DataSource{
		ID:              "source",
		TenantID:        7,
		KnowledgeBaseID: "kb",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}
	logs := &cancelSyncLogRepo{log: &types.SyncLog{
		ID:           "sync-log",
		DataSourceID: ds.ID,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}}
	localCtx, localCancel := context.WithCancelCause(context.Background())
	repoWiki := &RepoWikiSyncService{running: map[string]repoWikiRun{
		ds.ID: {syncLogID: logs.log.ID, cancel: localCancel},
	}}
	inspector := &cancelSyncTaskInspector{}
	svc := &DataSourceService{
		dsRepo:        newKBDeleteDSRepo(ds.KnowledgeBaseID, ds),
		syncLogRepo:   logs,
		repoWikiSync:  repoWiki,
		taskInspector: inspector,
	}

	result, err := svc.CancelSync(context.Background(), ds.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, result.Status)
	require.NotNil(t, result.FinishedAt)
	require.ErrorIs(t, svc.ensureRepoWikiSyncActive(context.Background(), ds.ID, result.ID), datasource.ErrSyncCanceled)
	require.Equal(t, types.DataSourceStatusActive, ds.Status)
	require.Equal(t, 1, inspector.calls)
	require.Equal(t, ds.ID, inspector.dataSourceID)
	require.Equal(t, logs.log.ID, inspector.syncLogID)

	select {
	case <-localCtx.Done():
		require.ErrorIs(t, context.Cause(localCtx), datasource.ErrSyncCanceled)
	case <-time.After(time.Second):
		t.Fatal("local source-Wiki run was not canceled")
	}
}

func TestCancelSyncRejectsCompletedAndUnsupportedRuns(t *testing.T) {
	t.Run("completed", func(t *testing.T) {
		ds := &types.DataSource{ID: "source", KnowledgeBaseID: "kb", Type: types.ConnectorTypeGitLabWiki}
		svc := &DataSourceService{
			dsRepo: newKBDeleteDSRepo(ds.KnowledgeBaseID, ds),
			syncLogRepo: &cancelSyncLogRepo{log: &types.SyncLog{
				ID: "done", DataSourceID: ds.ID, Status: types.SyncLogStatusSuccess,
			}},
		}
		_, err := svc.CancelSync(context.Background(), ds.ID)
		require.ErrorIs(t, err, datasource.ErrSyncNotRunning)
	})

	t.Run("unsupported connector", func(t *testing.T) {
		ds := &types.DataSource{ID: "source", KnowledgeBaseID: "kb", Type: types.ConnectorTypeRSS}
		svc := &DataSourceService{dsRepo: newKBDeleteDSRepo(ds.KnowledgeBaseID, ds)}
		_, err := svc.CancelSync(context.Background(), ds.ID)
		require.True(t, errors.Is(err, datasource.ErrSyncCancellationUnsupported))
	})
}

type cancellationFencedDataSourceRepo struct {
	*kbDeleteDSRepo
	syncStateWrites int
}

func (r *cancellationFencedDataSourceRepo) UpdateSyncState(context.Context, *types.DataSource) error {
	r.syncStateWrites++
	return nil
}

func TestProcessSyncCancellationWinsOverRepoWikiSetupFailure(t *testing.T) {
	registry := datasource.NewConnectorRegistry()
	require.NoError(t, registry.Register(gitlabwiki.NewConnector()))

	ds := &types.DataSource{
		ID:              "source",
		TenantID:        7,
		KnowledgeBaseID: "kb",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
		Config:          types.JSON(`{`),
	}
	repo := &cancellationFencedDataSourceRepo{kbDeleteDSRepo: newKBDeleteDSRepo(ds.KnowledgeBaseID, ds)}
	logs := &cancelSyncLogRepo{
		log: &types.SyncLog{
			ID:           "setup-log",
			DataSourceID: ds.ID,
			TenantID:     ds.TenantID,
			Status:       types.SyncLogStatusRunning,
			StartedAt:    time.Now().UTC(),
		},
		updateErr: datasource.ErrSyncCanceled,
	}
	svc := &DataSourceService{
		dsRepo:            repo,
		syncLogRepo:       logs,
		kbService:         &processSyncKBService{kb: repoWikiEnabledKB(ds.KnowledgeBaseID, ds.TenantID)},
		connectorRegistry: registry,
	}
	payload, err := json.Marshal(types.DataSourceSyncPayload{
		DataSourceID: ds.ID,
		TenantID:     ds.TenantID,
		SyncLogID:    logs.log.ID,
	})
	require.NoError(t, err)

	err = svc.ProcessSync(context.Background(), asynq.NewTask(types.TypeDataSourceSync, payload))
	require.NoError(t, err)
	require.Equal(t, 1, logs.updates)
	require.Zero(t, repo.syncStateWrites, "a canceled setup failure must not overwrite source state")
}
