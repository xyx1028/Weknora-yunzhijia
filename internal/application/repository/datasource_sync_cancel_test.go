package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSyncLogCancelRunningFencesLateCompletion(t *testing.T) {
	repo := NewSyncLogRepository(setupDataSourceRepoTestDB(t)).(*SyncLogRepository)
	ctx := context.Background()
	log := &types.SyncLog{
		ID:           "cancel-running",
		DataSourceID: "source",
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}
	require.NoError(t, repo.Create(ctx, log))

	canceled, err := repo.CancelRunning(ctx, log.ID)
	require.NoError(t, err)
	require.True(t, canceled)

	saved, err := repo.FindByID(ctx, log.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, saved.Status)
	require.NotNil(t, saved.FinishedAt)
	require.Empty(t, saved.ErrorMessage)

	lateCompletion := *saved
	lateCompletion.Status = types.SyncLogStatusSuccess
	lateCompletion.FinishedAt = nil
	require.ErrorIs(t, repo.UpdateResult(ctx, &lateCompletion), datasource.ErrSyncCanceled)

	saved, err = repo.FindByID(ctx, log.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusCanceled, saved.Status)

	canceled, err = repo.CancelRunning(ctx, log.ID)
	require.NoError(t, err)
	require.False(t, canceled)
}

func TestSyncLogClaimRunningReusesExistingRound(t *testing.T) {
	ctx := context.Background()
	db := setupDataSourceRepoTestDB(t)
	sources := NewDataSourceRepository(db)
	require.NoError(t, sources.Create(ctx, &types.DataSource{
		ID:              "claim-source",
		TenantID:        1,
		KnowledgeBaseID: "kb",
		Name:            "GitLab Wiki",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}))
	repo := NewSyncLogRepository(db).(*SyncLogRepository)

	first := &types.SyncLog{
		DataSourceID: "claim-source",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC(),
	}
	existing, claimed, err := repo.ClaimRunning(ctx, first)
	require.NoError(t, err)
	require.True(t, claimed)
	require.Nil(t, existing)
	require.NotEmpty(t, first.ID)

	second := &types.SyncLog{
		DataSourceID: "claim-source",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC().Add(time.Second),
	}
	existing, claimed, err = repo.ClaimRunning(ctx, second)
	require.NoError(t, err)
	require.False(t, claimed)
	require.NotNil(t, existing)
	require.Equal(t, first.ID, existing.ID)
	require.Empty(t, second.ID)

	canceled, err := repo.CancelRunning(ctx, first.ID)
	require.NoError(t, err)
	require.True(t, canceled)

	next := &types.SyncLog{
		DataSourceID: "claim-source",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    time.Now().UTC().Add(2 * time.Second),
	}
	_, claimed, err = repo.ClaimRunning(ctx, next)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotEqual(t, first.ID, next.ID)
}

func TestSyncLogResumeRunningDoesNotReviveSupersededRetry(t *testing.T) {
	ctx := context.Background()
	db := setupDataSourceRepoTestDB(t)
	sources := NewDataSourceRepository(db)
	require.NoError(t, sources.Create(ctx, &types.DataSource{
		ID:              "retry-source",
		TenantID:        1,
		KnowledgeBaseID: "kb",
		Name:            "GitLab Wiki",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}))
	repo := NewSyncLogRepository(db).(*SyncLogRepository)
	old := &types.SyncLog{
		ID:           "retrying-log",
		DataSourceID: "retry-source",
		TenantID:     1,
		Status:       types.SyncLogStatusFailed,
		StartedAt:    time.Now().UTC(),
	}
	require.NoError(t, repo.Create(ctx, old))
	newer := &types.SyncLog{
		DataSourceID: "retry-source",
		TenantID:     1,
		Status:       types.SyncLogStatusRunning,
		StartedAt:    old.StartedAt,
	}
	_, claimed, err := repo.ClaimRunning(ctx, newer)
	require.NoError(t, err)
	require.True(t, claimed)

	resumed, err := repo.ResumeRunning(ctx, old.ID)
	require.NoError(t, err)
	require.False(t, resumed)

	newer.Status = types.SyncLogStatusSuccess
	require.NoError(t, repo.UpdateResult(ctx, newer))
	resumed, err = repo.ResumeRunning(ctx, old.ID)
	require.NoError(t, err)
	require.False(t, resumed, "a newer terminal run must also supersede an old retry")

	saved, err := repo.FindByID(ctx, old.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusFailed, saved.Status)
}

func TestSyncLogResumeRunningIgnoresDeduplicatedCancellation(t *testing.T) {
	ctx := context.Background()
	db := setupDataSourceRepoTestDB(t)
	sources := NewDataSourceRepository(db)
	require.NoError(t, sources.Create(ctx, &types.DataSource{
		ID:              "dedupe-source",
		TenantID:        1,
		KnowledgeBaseID: "kb",
		Name:            "GitLab Wiki",
		Type:            types.ConnectorTypeGitLabWiki,
		Status:          types.DataSourceStatusActive,
	}))
	repo := NewSyncLogRepository(db).(*SyncLogRepository)
	now := time.Now().UTC()
	old := &types.SyncLog{ID: "retrying-log", DataSourceID: "dedupe-source", Status: types.SyncLogStatusFailed, StartedAt: now}
	duplicate := &types.SyncLog{
		ID: "duplicate-log", DataSourceID: "dedupe-source", Status: types.SyncLogStatusCanceled,
		StartedAt: now.Add(time.Second), ErrorMessage: types.SyncAlreadyRunningMessage,
	}
	require.NoError(t, repo.Create(ctx, old))
	require.NoError(t, repo.Create(ctx, duplicate))

	resumed, err := repo.ResumeRunning(ctx, old.ID)
	require.NoError(t, err)
	require.True(t, resumed)
	saved, err := repo.FindByID(ctx, old.ID)
	require.NoError(t, err)
	require.Equal(t, types.SyncLogStatusRunning, saved.Status)
}
