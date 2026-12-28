package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// DataSourceRepository provides data access for data sources
type DataSourceRepository struct {
	db *gorm.DB
}

// NewDataSourceRepository creates a new data source repository
func NewDataSourceRepository(db *gorm.DB) interfaces.DataSourceRepository {
	return &DataSourceRepository{db: db}
}

// Create inserts a new data source record
func (r *DataSourceRepository) Create(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	// GORM treats false as the zero value of bool. For a field tagged
	// default:true it replaces both the INSERT value and the in-memory field
	// with true, so a caller-selected false would be lost. Capture it, force
	// the column write, then restore the struct so Create's return value (and
	// the HTTP 201 body) match the database.
	syncDeletions := ds.SyncDeletions
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ds).Error; err != nil {
			return err
		}
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumn("sync_deletions", syncDeletions).Error
	})
	ds.SyncDeletions = syncDeletions
	return err
}

// FindByID retrieves a data source by ID
func (r *DataSourceRepository) FindByID(ctx context.Context, id string) (*types.DataSource, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var ds types.DataSource
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Where("deleted_at IS NULL").
		First(&ds).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrDataSourceNotFound
		}
		return nil, err
	}
	return &ds, nil
}

// FindByKnowledgeBase lists all data sources for a knowledge base
func (r *DataSourceRepository) FindByKnowledgeBase(ctx context.Context, kbID string) ([]*types.DataSource, error) {
	if kbID == "" {
		return nil, errors.New("knowledge base id is empty")
	}
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("knowledge_base_id = ?", kbID).
		Where("deleted_at IS NULL").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// Update updates an existing data source
func (r *DataSourceRepository) Update(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(ds).Updates(ds).Error; err != nil {
			return err
		}
		// GORM Updates(struct) deliberately skips zero values, which would make
		// a user-selected sync_deletions=false or manual-only schedule impossible to persist.
		return tx.Model(&types.DataSource{}).
			Where("id = ?", ds.ID).
			UpdateColumns(map[string]interface{}{
				"sync_deletions": ds.SyncDeletions,
				"sync_schedule":  ds.SyncSchedule,
			}).Error
	})
}

// UpdateSyncState updates only fields managed by sync execution. GORM's
// Updates(struct) skips zero values, so use a map here to persist cleared error
// messages without broadening the generic Update method.
func (r *DataSourceRepository) UpdateSyncState(ctx context.Context, ds *types.DataSource) error {
	if ds == nil {
		return errors.New("data source is nil")
	}
	if ds.ID == "" {
		return errors.New("data source id is empty")
	}
	// Only an explicit pause or resume may cross the paused boundary.
	// Evaluate against the stored status in the update itself, so a worker's
	// snapshot cannot undo a pause or resume that happened during fetching.
	status := gorm.Expr("CASE WHEN status = ? OR ? = ? THEN status ELSE ? END",
		types.DataSourceStatusPaused, ds.Status, types.DataSourceStatusPaused, ds.Status)
	if err := r.db.WithContext(ctx).
		Model(&types.DataSource{}).
		Where("id = ?", ds.ID).
		Updates(map[string]interface{}{
			"status":           status,
			"last_sync_at":     ds.LastSyncAt,
			"last_sync_cursor": ds.LastSyncCursor,
			"last_sync_result": ds.LastSyncResult,
			"error_message":    ds.ErrorMessage,
			"updated_at":       time.Now().UTC(),
		}).Error; err != nil {
		return err
	}
	return nil
}

// Delete performs a soft delete
func (r *DataSourceRepository) Delete(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("id is empty")
	}
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		Delete(&types.DataSource{}).Error; err != nil {
		return err
	}
	return nil
}

// FindActive retrieves all active data sources (used for scheduling)
func (r *DataSourceRepository) FindActive(ctx context.Context) ([]*types.DataSource, error) {
	var dataSources []*types.DataSource
	if err := r.db.WithContext(ctx).
		Where("status = ?", types.DataSourceStatusActive).
		Where("deleted_at IS NULL").
		Where("sync_schedule != ''").
		Order("created_at DESC").
		Find(&dataSources).Error; err != nil {
		return nil, err
	}
	return dataSources, nil
}

// SyncLogRepository provides data access for sync logs
type SyncLogRepository struct {
	db *gorm.DB
}

// lockDataSourceForSync serializes sync-log claims on a stable source row.
// A no-op update locks rows on PostgreSQL/MySQL and serializes SQLite writers.
func lockDataSourceForSync(tx *gorm.DB, dataSourceID string) error {
	lock := tx.Model(&types.DataSource{}).
		Where("id = ?", dataSourceID).
		UpdateColumn("updated_at", gorm.Expr("updated_at"))
	if lock.Error != nil {
		return lock.Error
	}
	if lock.RowsAffected != 0 {
		return nil
	}
	// Some MySQL modes report zero affected rows for a no-op update. Confirm
	// whether the source exists before treating the zero as a missing row.
	var source types.DataSource
	if err := tx.Select("id").Where("id = ?", dataSourceID).First(&source).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return datasource.ErrDataSourceNotFound
		}
		return err
	}
	return nil
}

// NewSyncLogRepository creates a new sync log repository
func NewSyncLogRepository(db *gorm.DB) interfaces.SyncLogRepository {
	return &SyncLogRepository{db: db}
}

// Create inserts a new sync log entry
func (r *SyncLogRepository) Create(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if err := r.db.WithContext(ctx).Create(log).Error; err != nil {
		return err
	}
	return nil
}

// ClaimRunning atomically reserves a source's active-sync slot. Locking the
// stable data-source row serializes producers even though sync_logs has no
// portable partial-unique index across every supported database.
func (r *SyncLogRepository) ClaimRunning(
	ctx context.Context,
	log *types.SyncLog,
) (existing *types.SyncLog, claimed bool, err error) {
	if log == nil || log.DataSourceID == "" {
		return nil, false, errors.New("sync log data source id is empty")
	}
	if log.Status != types.SyncLogStatusRunning {
		return nil, false, errors.New("claimed sync log must be running")
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockDataSourceForSync(tx, log.DataSourceID); err != nil {
			return err
		}

		var running types.SyncLog
		findErr := tx.Where("data_source_id = ? AND status = ?", log.DataSourceID, types.SyncLogStatusRunning).
			Order("started_at DESC").
			First(&running).Error
		switch {
		case findErr == nil:
			copy := running
			existing = &copy
			return nil
		case !errors.Is(findErr, gorm.ErrRecordNotFound):
			return findErr
		}
		if createErr := tx.Create(log).Error; createErr != nil {
			return createErr
		}
		claimed = true
		return nil
	})
	return existing, claimed, err
}

// ResumeRunning reclaims a retrying round only when no newer log exists and
// no other log has claimed the same source. The transaction uses the same
// source-row lock as initial claims, preventing an older Asynq retry from
// reviving beside a newer manual or scheduled round.
func (r *SyncLogRepository) ResumeRunning(ctx context.Context, syncLogID string) (resumed bool, err error) {
	if syncLogID == "" {
		return false, errors.New("sync log id is empty")
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var log types.SyncLog
		if findErr := tx.Where("id = ?", syncLogID).First(&log).Error; findErr != nil {
			if errors.Is(findErr, gorm.ErrRecordNotFound) {
				return datasource.ErrSyncLogNotFound
			}
			return findErr
		}
		switch log.Status {
		case types.SyncLogStatusCanceled:
			return datasource.ErrSyncCanceled
		case types.SyncLogStatusSuccess, types.SyncLogStatusPartial:
			return datasource.ErrSyncNotRunning
		}
		if err := lockDataSourceForSync(tx, log.DataSourceID); err != nil {
			return err
		}

		// A later (or timestamp-tied concurrent) log is an explicit new attempt,
		// even when it has already finished or was canceled. An old Asynq retry
		// must never replay after that newer attempt and overwrite its cursor or
		// Wiki output.
		var newer types.SyncLog
		newerErr := tx.Where("data_source_id = ? AND id <> ? AND started_at >= ?", log.DataSourceID, log.ID, log.StartedAt).
			Where("status != ? OR COALESCE(error_message, '') != ?", types.SyncLogStatusCanceled, types.SyncAlreadyRunningMessage).
			Order("started_at DESC").
			First(&newer).Error
		switch {
		case newerErr == nil:
			return nil
		case !errors.Is(newerErr, gorm.ErrRecordNotFound):
			return newerErr
		}

		var other types.SyncLog
		otherErr := tx.Where("data_source_id = ? AND status = ? AND id <> ?", log.DataSourceID, types.SyncLogStatusRunning, log.ID).
			Order("started_at DESC").
			First(&other).Error
		switch {
		case otherErr == nil:
			return nil
		case !errors.Is(otherErr, gorm.ErrRecordNotFound):
			return otherErr
		}

		now := time.Now().UTC()
		result := tx.Model(&types.SyncLog{}).
			Where("id = ? AND status != ?", log.ID, types.SyncLogStatusCanceled).
			Updates(map[string]interface{}{
				"status":        types.SyncLogStatusRunning,
				"finished_at":   nil,
				"error_message": "",
				"updated_at":    now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return datasource.ErrSyncCanceled
		}
		resumed = true
		return nil
	})
	return resumed, err
}

// FindByID retrieves a sync log by ID
func (r *SyncLogRepository) FindByID(ctx context.Context, id string) (*types.SyncLog, error) {
	if id == "" {
		return nil, errors.New("id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, datasource.ErrSyncLogNotFound
		}
		return nil, err
	}
	return &log, nil
}

// FindByDataSource lists sync logs for a data source with pagination
func (r *SyncLogRepository) FindByDataSource(ctx context.Context, dsID string, limit int, offset int) ([]*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	var logs []*types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Order("started_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&logs).Error; err != nil {
		return nil, err
	}
	return logs, nil
}

// FindLatest returns the running sync, or the latest actual run if none is
// running. A rejected duplicate remains in history but must not hide the work
// it collided with, including after that work finishes.
func (r *SyncLogRepository) FindLatest(ctx context.Context, dsID string) (*types.SyncLog, error) {
	if dsID == "" {
		return nil, errors.New("data source id is empty")
	}
	var log types.SyncLog
	if err := r.db.WithContext(ctx).
		Where("data_source_id = ?", dsID).
		Where("status != ? OR COALESCE(error_message, '') != ?", types.SyncLogStatusCanceled, types.SyncAlreadyRunningMessage).
		Order("CASE WHEN status = 'running' THEN 0 ELSE 1 END ASC").
		Order("started_at DESC").
		Limit(1).
		First(&log).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &log, nil
}

// HasRunningSync checks if a data source has any sync currently in "running" status.
func (r *SyncLogRepository) HasRunningSync(ctx context.Context, dsID string) (bool, error) {
	if dsID == "" {
		return false, errors.New("data source id is empty")
	}
	var count int64
	if err := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status = ?", types.SyncLogStatusRunning).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// Update updates an existing sync log entry
func (r *SyncLogRepository) Update(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if log.ID == "" {
		return errors.New("sync log id is empty")
	}
	query := r.db.WithContext(ctx).Model(log)
	// A user cancellation is a terminal compare-and-set operation. Later work
	// from an already-running worker must not turn the record back into a
	// failed or successful run.
	if log.Status != types.SyncLogStatusCanceled {
		query = query.Where("status != ?", types.SyncLogStatusCanceled)
	}
	result := query.Updates(log)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 && log.Status != types.SyncLogStatusCanceled {
		return datasource.ErrSyncCanceled
	}
	return nil
}

// UpdateResult updates only fields produced by sync execution. Use an explicit
// map so empty error messages are written when a later sync succeeds. A
// canceled round is terminal, so a worker that finishes after cancellation
// cannot revive it.
func (r *SyncLogRepository) UpdateResult(ctx context.Context, log *types.SyncLog) error {
	if log == nil {
		return errors.New("sync log is nil")
	}
	if log.ID == "" {
		return errors.New("sync log id is empty")
	}
	result := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("id = ? AND status != ?", log.ID, types.SyncLogStatusCanceled).
		Updates(map[string]interface{}{
			"status":        log.Status,
			"finished_at":   log.FinishedAt,
			"items_total":   log.ItemsTotal,
			"items_created": log.ItemsCreated,
			"items_updated": log.ItemsUpdated,
			"items_deleted": log.ItemsDeleted,
			"items_skipped": log.ItemsSkipped,
			"items_failed":  log.ItemsFailed,
			"error_message": log.ErrorMessage,
			"result":        log.Result,
			"updated_at":    time.Now().UTC(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return datasource.ErrSyncCanceled
	}
	return nil
}

// UpdateProgress updates only progress and never revives a finished/canceled run.
func (r *SyncLogRepository) UpdateProgress(ctx context.Context, log *types.SyncLog) error {
	if log == nil || log.ID == "" {
		return errors.New("sync log id is empty")
	}
	return r.db.WithContext(ctx).Model(&types.SyncLog{}).
		Where("id = ? AND status = ?", log.ID, types.SyncLogStatusRunning).
		Updates(map[string]interface{}{"result": log.Result, "updated_at": time.Now().UTC()}).Error
}

// CancelRunning atomically transitions one active round to canceled. The
// compare-and-set prevents a late user click from overwriting a completed run,
// and prevents a late worker completion from reviving a cancellation.
func (r *SyncLogRepository) CancelRunning(ctx context.Context, syncLogID string) (bool, error) {
	if syncLogID == "" {
		return false, errors.New("sync log id is empty")
	}
	now := time.Now().UTC()
	result := r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("id = ? AND status = ?", syncLogID, types.SyncLogStatusRunning).
		Updates(map[string]interface{}{
			"status":        types.SyncLogStatusCanceled,
			"finished_at":   &now,
			"error_message": "",
			"updated_at":    now,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// CancelPendingByDataSource marks all non-terminal sync logs for a data source as canceled.
func (r *SyncLogRepository) CancelPendingByDataSource(ctx context.Context, dsID string) error {
	if dsID == "" {
		return errors.New("data source id is empty")
	}
	now := time.Now().UTC()
	return r.db.WithContext(ctx).
		Model(&types.SyncLog{}).
		Where("data_source_id = ?", dsID).
		Where("status IN ?", []string{types.SyncLogStatusRunning, "pending"}).
		Updates(map[string]interface{}{
			"status":        types.SyncLogStatusCanceled,
			"finished_at":   &now,
			"error_message": "data source deleted",
		}).Error
}

// CleanupOldLogs applies each source's retention policy, including soft-deleted
// sources. Missing sources and non-positive policies use the default (normally
// 30 days). Failed logs of live sources may still be retried by Asynq.
func (r *SyncLogRepository) CleanupOldLogs(ctx context.Context, defaultRetentionDays int) error {
	if defaultRetentionDays <= 0 {
		defaultRetentionDays = 30
	}
	var periods []int
	if err := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
		Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", defaultRetentionDays).
		Distinct().Pluck("sync_log_retention_days", &periods).Error; err != nil {
		return err
	}
	periods = append(periods, defaultRetentionDays)
	now := time.Now().UTC()
	sourceByID := "data_sources.id = sync_logs.data_source_id"
	sourceMatch := sourceByID + " AND data_sources.tenant_id = sync_logs.tenant_id"
	liveSource := r.db.WithContext(ctx).Model(&types.DataSource{}).Select("1").Where(sourceByID)
	terminal := r.db.WithContext(ctx).
		Where("status IN ?", []string{
			types.SyncLogStatusSuccess, types.SyncLogStatusPartial, types.SyncLogStatusCanceled,
		}).
		Or("status = ? AND NOT EXISTS (?)", types.SyncLogStatusFailed, liveSource)
	for _, days := range periods {
		// A very large user policy must not overflow a time.Duration and turn
		// into a recent cutoff. No valid log can predate year 1.
		if days > now.Year()*366 {
			continue
		}
		cutoff := now.AddDate(0, 0, -days)
		if cutoff.Year() < 1 {
			continue
		}
		sources := r.db.WithContext(ctx).Unscoped().Model(&types.DataSource{}).
			Select("1")
		policy := "EXISTS (?)"
		if days == defaultRetentionDays {
			// Also retire orphan logs after the default horizon instead of
			// keeping them forever once their source has been removed.
			policy = "NOT EXISTS (?)"
			sources = sources.Where(sourceByID).
				Where("sync_log_retention_days > 0 AND sync_log_retention_days <> ?", days)
		} else {
			sources = sources.Where(sourceMatch).
				Where("sync_log_retention_days = ?", days)
		}
		if err := r.db.WithContext(ctx).
			Where(terminal).
			Where("COALESCE(finished_at, started_at) < ?", cutoff).
			Where(policy, sources).
			Delete(&types.SyncLog{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// PatchSyncSettings never writes runtime state or fields omitted by the request.
func (r *DataSourceRepository) PatchSyncSettings(
	ctx context.Context, ds *types.DataSource, expectedConfig types.JSON, fields []string,
) error {
	if ds == nil || ds.ID == "" || ds.TenantID == 0 || len(fields) == 0 {
		return errors.New("data source identity and settings are required")
	}
	values := map[string]any{}
	query := r.db.WithContext(ctx).Model(&types.DataSource{}).
		Where("id = ? AND tenant_id = ?", ds.ID, ds.TenantID)
	for _, field := range fields {
		switch field {
		case "sync_schedule":
			values[field] = ds.SyncSchedule
		case "sync_mode":
			values[field] = ds.SyncMode
		case "conflict_strategy":
			values[field] = ds.ConflictStrategy
		case "sync_deletions":
			values[field] = ds.SyncDeletions
		case "config":
			values[field] = ds.Config
			// Config includes credentials and connector settings. Refuse to replace
			// them if another request changed them while selection was being edited.
			query = query.Where("config = ?", expectedConfig)
		default:
			return errors.New("unsupported sync setting")
		}
	}
	result := query.Updates(values)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return types.ErrDataSourceSettingsConflict
	}
	return nil
}
