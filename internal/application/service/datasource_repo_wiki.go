package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
)

// processRepoWikiSync runs one GitLab source-code Wiki round and persists its
// outcome. It replaces the document fetch/ingest path for
// types.ConnectorTypeGitLabWiki: that connector publishes wiki pages, so there
// are no knowledge items to write.
//
// A failed round leaves the published wiki untouched and keeps the previous
// cursor, so the next attempt resumes from the last fully published commit.
func (s *DataSourceService) processRepoWikiSync(
	ctx context.Context,
	ds *types.DataSource,
	kb *types.KnowledgeBase,
	syncLog *types.SyncLog,
	config *types.DataSourceConfig,
	payload types.DataSourceSyncPayload,
	wasPaused bool,
) error {
	// A task retry must reclaim the active slot before it changes an older
	// failed record back to running. Otherwise a manual/scheduled round that
	// started during retry backoff could run beside this stale worker.
	if syncLog.Status == types.SyncLogStatusFailed || syncLog.ErrorMessage != "" {
		resumed, err := s.syncLogRepo.ResumeRunning(ctx, syncLog.ID)
		if errors.Is(err, datasource.ErrSyncCanceled) || errors.Is(err, datasource.ErrSyncNotRunning) {
			return nil
		}
		if err != nil {
			return err
		}
		if !resumed {
			logger.Infof(ctx, "[RepoWiki] retry superseded by another running sync: ds=%s log=%s", ds.ID, syncLog.ID)
			return s.cancelSyncLog(ctx, syncLog, ErrRepoWikiBusy.Error())
		}
		syncLog.Status = types.SyncLogStatusRunning
		syncLog.FinishedAt = nil
		syncLog.ErrorMessage = ""
	}
	if s.repoWikiSync == nil {
		message := "source-code Wiki sync is not available on this deployment"
		result := &types.SyncResult{RepoWiki: &types.RepoWikiSyncDetail{
			Stage: types.RepoWikiStageConnect, Trigger: payload.Trigger,
		}}
		resultJSON, _ := result.ToJSON()
		_ = s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, message, wasPaused)
		return errors.New(message)
	}

	cursor, err := ds.ParseSyncCursor()
	if err != nil {
		logger.Warnf(ctx, "[RepoWiki] unreadable cursor for ds=%s, regenerating: %v", ds.ID, err)
		cursor = nil
	}
	latestDetail := types.RepoWikiSyncDetail{Trigger: payload.Trigger}
	var savedAt time.Time
	var savedPhase string
	persistProgress := func(detail types.RepoWikiSyncDetail) {
		latestDetail = detail
		phase := detail.Stage
		if detail.Progress != nil {
			phase = detail.Progress.Phase
		}
		if phase == savedPhase && time.Since(savedAt) < 2*time.Second {
			return
		}
		result := &types.SyncResult{RepoWiki: &detail}
		resultJSON, marshalErr := result.ToJSON()
		if marshalErr != nil {
			return
		}
		snapshot := *syncLog
		snapshot.Result = resultJSON
		var saveErr error
		if writer, ok := s.syncLogRepo.(interface {
			UpdateProgress(context.Context, *types.SyncLog) error
		}); ok {
			saveErr = writer.UpdateProgress(ctx, &snapshot)
		} else {
			saveErr = s.syncLogRepo.UpdateResult(ctx, &snapshot)
		}
		if saveErr != nil {
			logger.Warnf(ctx, "[RepoWiki] failed to save progress: ds=%s", ds.ID)
			return
		}
		savedAt, savedPhase = time.Now(), phase
	}
	ensureActive := func(checkCtx context.Context) error {
		return s.ensureRepoWikiSyncActive(checkCtx, ds.ID, syncLog.ID)
	}

	out, syncErr := s.repoWikiSync.Sync(ctx, RepoWikiSyncInput{
		DataSource:    ds,
		KnowledgeBase: kb,
		Config:        config,
		Cursor:        cursor,
		Trigger:       payload.Trigger,
		SyncLogID:     syncLog.ID,
		EnsureActive:  ensureActive,
		Progress:      persistProgress,
	})
	if errors.Is(syncErr, datasource.ErrSyncCanceled) {
		logger.Infof(ctx, "[RepoWiki] sync canceled by user: ds=%s log=%s", ds.ID, syncLog.ID)
		return nil
	}
	if activeErr := ensureActive(ctx); activeErr != nil {
		if errors.Is(activeErr, datasource.ErrSyncCanceled) {
			logger.Infof(ctx, "[RepoWiki] sync canceled by user: ds=%s log=%s", ds.ID, syncLog.ID)
			return nil
		}
		// Do not write a source result when this worker cannot establish that
		// it still owns the running log. A retry can recover once the durable
		// state store is reachable again.
		return errors.Join(syncErr, activeErr)
	}
	if errors.Is(syncErr, ErrRepoWikiBusy) {
		// Manual and scheduled triggers collided: one generation is already
		// running for this binding, so this record is closed instead of
		// starting a second analysis of the same repository.
		logger.Infof(ctx, "[RepoWiki] run already in progress, cancelling duplicate: ds=%s", ds.ID)
		return s.cancelSyncLog(ctx, syncLog, ErrRepoWikiBusy.Error())
	}
	if syncErr != nil {
		detail := latestDetail
		detail.Stage = RepoWikiStageOf(syncErr)
		result := &types.SyncResult{RepoWiki: &detail}
		resultJSON, _ := result.ToJSON()
		message := fmt.Sprintf("%s stage failed: %v", detail.Stage, syncErr)
		logger.Errorf(ctx, "[RepoWiki] sync failed: ds=%s %s", ds.ID, message)
		if repoWikiWillRetry(ctx, syncErr) {
			if detail.Progress == nil {
				detail.Progress = &types.RepoWikiProgress{}
			}
			detail.Progress.Phase = "retry_wait"
			detail.Progress.UpdatedAt = time.Now().UTC()
			resultJSON, _ = result.ToJSON()
			syncLog.Status = types.SyncLogStatusRunning
			syncLog.FinishedAt = nil
			syncLog.ErrorMessage = message
			syncLog.Result = resultJSON
			// Keep the run active through executor backoff, so manual sync
			// reuses it instead of creating a competing generation.
			return errors.Join(syncErr, s.syncLogRepo.UpdateResult(ctx, syncLog))
		}
		_ = s.updateSyncRunResult(ctx, ds, syncLog, result, resultJSON,
			types.SyncLogStatusFailed, message, wasPaused)
		return syncErr
	}

	result := out.Result
	result.RepoWiki = &out.Detail
	if out.Cursor != nil {
		if cursorJSON, err := out.Cursor.ToJSON(); err == nil {
			ds.LastSyncCursor = cursorJSON
		}
	}
	ds.LastSyncAt = timePtr(time.Now().UTC())

	status := types.SyncLogStatusSuccess
	message := ""
	if len(out.Detail.Pending) > 0 {
		status = types.SyncLogStatusPartial
		message = fmt.Sprintf("%d page(s) failed to publish and will be retried", len(out.Detail.Pending))
	}
	if len(out.Detail.Conflicts) > 0 {
		if status == types.SyncLogStatusSuccess {
			status = types.SyncLogStatusPartial
		}
		if message != "" {
			message += "; "
		}
		message += fmt.Sprintf("%d page(s) kept their manually edited version", len(out.Detail.Conflicts))
	}

	resultJSON, _ := result.ToJSON()
	if err := s.updateSyncRunResult(ctx, ds, syncLog, &result, resultJSON, status, message, wasPaused); err != nil {
		return err
	}
	logger.Infof(ctx, "[RepoWiki] sync completed: ds=%s mode=%s commit=%s status=%s",
		ds.ID, out.Detail.Mode, out.Detail.Commit, status)
	return nil
}

// ensureRepoWikiSyncActive reads the durable sync log with a context that
// survives an asynq cancellation signal. The status is the cross-replica
// ownership fence: work may continue only while this exact log is still
// running for this data source.
func (s *DataSourceService) ensureRepoWikiSyncActive(
	ctx context.Context,
	dataSourceID string,
	syncLogID string,
) error {
	if s.syncLogRepo == nil || dataSourceID == "" || syncLogID == "" {
		return errors.New("source-Wiki sync ownership is unavailable")
	}
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	log, err := s.syncLogRepo.FindByID(checkCtx, syncLogID)
	if err != nil {
		return fmt.Errorf("read source-Wiki sync ownership: %w", err)
	}
	if log == nil || log.DataSourceID != dataSourceID || log.Status != types.SyncLogStatusRunning {
		return datasource.ErrSyncCanceled
	}
	return nil
}

func repoWikiWillRetry(ctx context.Context, err error) bool {
	if errors.Is(err, asynq.SkipRetry) {
		return false
	}
	if retried, maxRetry, ok := types.TaskRetryMetadataFromContext(ctx); ok {
		return retried < maxRetry
	}
	retried, retriedOK := asynq.GetRetryCount(ctx)
	maxRetry, maxOK := asynq.GetMaxRetry(ctx)
	return retriedOK && maxOK && retried < maxRetry
}
