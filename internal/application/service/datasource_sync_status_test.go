package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestManualSyncReusesRunningWorkAfterDuplicateWasCanceled(t *testing.T) {
	f := newSQLiteDataSourceDeleteFixture(t)
	ctx := context.Background()
	duplicate := &types.SyncLog{
		ID: "duplicate", DataSourceID: f.ds.ID, TenantID: f.ds.TenantID,
		Status: types.SyncLogStatusCanceled, StartedAt: time.Now().Add(time.Minute),
		ErrorMessage: types.SyncAlreadyRunningMessage,
	}
	require.NoError(t, f.syncLogRepo.Create(ctx, duplicate))
	// No enqueuer: a duplicate must return before creating or enqueueing work.
	svc := &DataSourceService{dsRepo: f.dsRepo, syncLogRepo: f.syncLogRepo}
	for range 2 {
		log, err := svc.ManualSync(ctx, f.ds.ID)
		require.NoError(t, err)
		require.Equal(t, f.runningLog.ID, log.ID)
	}
	logs, err := f.syncLogRepo.FindByDataSource(ctx, f.ds.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, logs, 3)

	listed, err := svc.ListDataSources(ctx, f.ds.KnowledgeBaseID)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, f.runningLog.ID, listed[0].LatestSyncLog.ID)
}
