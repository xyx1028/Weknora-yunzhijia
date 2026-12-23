CREATE TABLE im_archive_groups (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    name VARCHAR(120) NOT NULL,
    platform VARCHAR(20) NOT NULL,
    group_id VARCHAR(255) NOT NULL,
    UNIQUE (tenant_id, platform, group_id)
);

ALTER TABLE im_channels ADD COLUMN archive_enabled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE im_channels ADD COLUMN archive_group_id VARCHAR(36) REFERENCES im_archive_groups(id) ON DELETE SET NULL;
CREATE INDEX idx_im_channels_archive_group ON im_channels(archive_group_id);
