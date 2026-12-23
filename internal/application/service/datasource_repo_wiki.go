package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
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

	out, syncErr := s.repoWikiSync.Sync(ctx, RepoWikiSyncInput{
		DataSource:    ds,
		KnowledgeBase: kb,
		Config:        config,
		Cursor:        cursor,
		Trigger:       payload.Trigger,
	})
	if errors.Is(syncErr, ErrRepoWikiBusy) {
		// Manual and scheduled triggers collided: one generation is already
		// running for this binding, so this record is closed instead of
		// starting a second analysis of the same repository.
		logger.Infof(ctx, "[RepoWiki] run already in progress, cancelling duplicate: ds=%s", ds.ID)
		return s.cancelSyncLog(ctx, syncLog, ErrRepoWikiBusy.Error())
	}
	if syncErr != nil {
		detail := types.RepoWikiSyncDetail{
			Stage:   RepoWikiStageOf(syncErr),
			Trigger: payload.Trigger,
		}
		result := &types.SyncResult{RepoWiki: &detail}
		resultJSON, _ := result.ToJSON()
		message := fmt.Sprintf("%s stage failed: %v", detail.Stage, syncErr)
		logger.Errorf(ctx, "[RepoWiki] sync failed: ds=%s %s", ds.ID, message)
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
