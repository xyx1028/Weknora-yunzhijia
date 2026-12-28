package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestMatchesDataSourceSync(t *testing.T) {
	for _, tt := range []struct {
		name         string
		taskType     string
		payload      string
		dataSourceID string
		syncLogID    string
		want         bool
	}{
		{
			name:         "exact match",
			taskType:     types.TypeDataSourceSync,
			payload:      `{"data_source_id":"source","sync_log_id":"log"}`,
			dataSourceID: "source",
			syncLogID:    "log",
			want:         true,
		},
		{
			name:         "newer sync log",
			taskType:     types.TypeDataSourceSync,
			payload:      `{"data_source_id":"source","sync_log_id":"newer"}`,
			dataSourceID: "source",
			syncLogID:    "log",
		},
		{
			name:         "other data source",
			taskType:     types.TypeDataSourceSync,
			payload:      `{"data_source_id":"other","sync_log_id":"log"}`,
			dataSourceID: "source",
			syncLogID:    "log",
		},
		{
			name:         "other task type",
			taskType:     types.TypeDocumentProcess,
			payload:      `{"data_source_id":"source","sync_log_id":"log"}`,
			dataSourceID: "source",
			syncLogID:    "log",
		},
		{
			name:         "malformed payload",
			taskType:     types.TypeDataSourceSync,
			payload:      `{`,
			dataSourceID: "source",
			syncLogID:    "log",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, matchesDataSourceSync(
				tt.taskType, []byte(tt.payload), tt.dataSourceID, tt.syncLogID,
			))
		})
	}
}

func TestCancelTasksForDataSourceSyncRemovesOnlyTargetRound(t *testing.T) {
	server := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: server.Addr()})
	client := asynq.NewClientFromRedisClient(redisClient)
	t.Cleanup(func() {
		_ = client.Close()
		_ = redisClient.Close()
	})
	inspector := &asynqTaskInspector{
		inspector: asynq.NewInspectorFromRedisClient(redisClient),
		redis:     redisClient,
	}
	enqueue := func(taskID, payload string, options ...asynq.Option) {
		t.Helper()
		_, err := client.Enqueue(
			asynq.NewTask(types.TypeDataSourceSync, []byte(payload)),
			append([]asynq.Option{asynq.Queue(types.QueueSync), asynq.TaskID(taskID)}, options...)...,
		)
		require.NoError(t, err)
	}
	enqueue("target-pending", `{"data_source_id":"source","sync_log_id":"target"}`)
	enqueue("target-scheduled", `{"data_source_id":"source","sync_log_id":"target"}`,
		asynq.ProcessAt(time.Now().Add(time.Hour)))
	enqueue("newer-round", `{"data_source_id":"source","sync_log_id":"newer"}`)
	enqueue("other-source", `{"data_source_id":"other","sync_log_id":"target"}`)

	deleted, cancelled, err := inspector.CancelTasksForDataSourceSync(
		context.Background(), "source", "target",
	)
	require.NoError(t, err)
	require.Equal(t, 2, deleted)
	require.Zero(t, cancelled)

	pending, err := inspector.inspector.ListPendingTasks(types.QueueSync, asynq.PageSize(10), asynq.Page(1))
	require.NoError(t, err)
	require.Len(t, pending, 2)
	require.True(t, hasTaskID(pending, "newer-round"))
	require.True(t, hasTaskID(pending, "other-source"))

	scheduled, err := inspector.inspector.ListScheduledTasks(types.QueueSync, asynq.PageSize(10), asynq.Page(1))
	if !errors.Is(err, asynq.ErrQueueNotFound) {
		require.NoError(t, err)
		require.Empty(t, scheduled)
	}
}
