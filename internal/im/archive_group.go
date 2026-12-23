package im

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

var ErrArchiveGroupInUse = errors.New("archive group is in use by an IM channel")

// ArchiveGroup is a reusable, workspace-scoped source of chat history.
type ArchiveGroup struct {
	ID       string `json:"id" gorm:"primaryKey"`
	TenantID uint64 `json:"-"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	GroupID  string `json:"group_id"`
}

func (ArchiveGroup) TableName() string { return "im_archive_groups" }

func (s *Service) ListArchiveGroups(ctx context.Context, tenantID uint64) ([]ArchiveGroup, error) {
	groups := make([]ArchiveGroup, 0)
	err := s.db.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("name, id").Find(&groups).Error
	return groups, err
}

func (s *Service) getArchiveGroup(ctx context.Context, tenantID uint64, id string) (ArchiveGroup, error) {
	var group ArchiveGroup
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&group).Error
	return group, err
}

func (s *Service) CreateArchiveGroup(ctx context.Context, tenantID uint64, name, groupID string) (ArchiveGroup, error) {
	group := ArchiveGroup{
		ID: uuid.NewString(), TenantID: tenantID, Platform: string(PlatformYunzhijia),
		Name: strings.TrimSpace(name), GroupID: strings.TrimSpace(groupID),
	}
	if err := s.db.WithContext(ctx).Create(&group).Error; err != nil {
		return ArchiveGroup{}, err
	}
	return group, nil
}

// RenameArchiveGroup changes the display name without retargeting its channels.
func (s *Service) RenameArchiveGroup(ctx context.Context, tenantID uint64, id, name string) (ArchiveGroup, error) {
	group, err := s.getArchiveGroup(ctx, tenantID, id)
	if err != nil {
		return ArchiveGroup{}, err
	}
	group.Name = strings.TrimSpace(name)
	err = s.db.WithContext(ctx).Model(&group).Where("tenant_id = ?", tenantID).Update("name", group.Name).Error
	return group, err
}

func (s *Service) DeleteArchiveGroup(ctx context.Context, tenantID uint64, id string) (bool, error) {
	var count int64
	if err := s.db.WithContext(ctx).Model(&IMChannel{}).
		Where("tenant_id = ? AND archive_group_id = ?", tenantID, id).Count(&count).Error; err != nil {
		return false, err
	}
	if count != 0 {
		return false, ErrArchiveGroupInUse
	}
	result := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).Delete(&ArchiveGroup{})
	return result.RowsAffected > 0, result.Error
}

func ValidArchiveGroupName(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && utf8.RuneCountInString(value) <= 120
}

func ValidArchiveGroupID(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && len(value) <= 255 && strings.IndexFunc(value, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || strings.ContainsRune("_-+=/.", r))
	}) == -1
}

func (s *Service) SetChannelArchive(ctx context.Context, channel *IMChannel, enabled *bool, id *string) error {
	if enabled != nil {
		channel.ArchiveEnabled = *enabled
	}
	if id != nil {
		group := strings.TrimSpace(*id)
		channel.ArchiveGroupID = nil
		if group != "" {
			channel.ArchiveGroupID = &group
		}
	}
	if channel.ArchiveGroupID != nil {
		group, err := s.getArchiveGroup(ctx, channel.TenantID, *channel.ArchiveGroupID)
		if err != nil || group.Platform != string(PlatformYunzhijia) || channel.Platform != string(PlatformYunzhijia) {
			return errors.New("archive group not found")
		}
	}
	if !channel.ArchiveEnabled {
		return nil
	}
	if channel.Platform != string(PlatformYunzhijia) || ResolveMode(channel, "webhook") != "webhook" {
		return errors.New("group archiving requires a Yunzhijia webhook channel")
	}
	if channel.ArchiveGroupID == nil || channel.KnowledgeBaseID == "" {
		return errors.New("group archiving requires a source group and a file-saving knowledge base")
	}
	if !archiveCallbackSigned(channel) {
		return errors.New("group archiving requires a webhook signing secret")
	}
	return types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, channel.KnowledgeBaseID)
}

func archiveCallbackSigned(channel *IMChannel) bool {
	var credentials struct {
		Secret string `json:"secret"`
	}
	return json.Unmarshal(channel.Credentials, &credentials) == nil && strings.TrimSpace(credentials.Secret) != ""
}
