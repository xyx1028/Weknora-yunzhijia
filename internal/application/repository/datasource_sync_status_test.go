package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSyncLogStatusKeepsActiveRunVisibleAcrossDuplicateRequests(t *testing.T) {
	db := setupDataSourceRepoTestDB(t)
	repo := NewSyncLogRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	active := &types.SyncLog{ID: "active", DataSourceID: "source", Status: types.SyncLogStatusRunning, StartedAt: now}
	duplicate := &types.SyncLog{ID: "duplicate", DataSourceID: "source", Status: types.SyncLogStatusCanceled,
		StartedAt: now.Add(time.Minute), ErrorMessage: types.SyncAlreadyRunningMessage}
	other := &types.SyncLog{ID: "other", DataSourceID: "other-source", Status: types.SyncLogStatusRunning,
		StartedAt: now.Add(2 * time.Minute)}
	for _, log := range []*types.SyncLog{active, duplicate, other} {
		require.NoError(t, repo.Create(ctx, log))
	}
	current, err := repo.FindLatest(ctx, "source")
	require.NoError(t, err)
	require.Equal(t, active.ID, current.ID)

	active.Status = types.SyncLogStatusSuccess
	require.NoError(t, repo.UpdateResult(ctx, active))
	current, err = repo.FindLatest(ctx, "source")
	require.NoError(t, err)
	require.Equal(t, active.ID, current.ID, "the later canceled duplicate must not hide completion")
	require.Equal(t, types.SyncLogStatusSuccess, current.Status)

	history, err := repo.FindByDataSource(ctx, "source", 10, 0)
	require.NoError(t, err)
	require.Len(t, history, 2, "duplicate history remains available")

	canceled := &types.SyncLog{ID: "canceled", DataSourceID: "source", Status: types.SyncLogStatusCanceled,
		StartedAt: now.Add(3 * time.Minute)}
	require.NoError(t, repo.Create(ctx, canceled))
	current, err = repo.FindLatest(ctx, "source")
	require.NoError(t, err)
	require.Equal(t, canceled.ID, current.ID, "a real cancellation still becomes the latest outcome")

	current, err = repo.FindLatest(ctx, "missing")
	require.NoError(t, err)
	require.Nil(t, current)
}

func TestSyncLogProgressDoesNotReviveTerminalRun(t *testing.T) {
	repo := NewSyncLogRepository(setupDataSourceRepoTestDB(t)).(*SyncLogRepository)
	ctx := context.Background()
	log := &types.SyncLog{ID: "progress", DataSourceID: "source", Status: types.SyncLogStatusRunning}
	require.NoError(t, repo.Create(ctx, log))
	log.Result = types.JSON(`{"repo_wiki":{"stage":"analyze"}}`)
	require.NoError(t, repo.UpdateProgress(ctx, log))
	saved, err := repo.FindByID(ctx, log.ID)
	require.NoError(t, err)
	require.Equal(t, log.Result, saved.Result)
	log.Status = types.SyncLogStatusCanceled
	require.NoError(t, repo.UpdateResult(ctx, log))
	log.Status = types.SyncLogStatusRunning
	log.Result = types.JSON(`{"repo_wiki":{"stage":"publish"}}`)
	require.NoError(t, repo.UpdateProgress(ctx, log))
	saved, err = repo.FindByID(ctx, log.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, saved.Status)
	require.Contains(t, saved.Result.ToString(), "analyze")
}
