DROP INDEX idx_im_channels_archive_group;
ALTER TABLE im_channels DROP COLUMN archive_group_id;
ALTER TABLE im_channels DROP COLUMN archive_enabled;
DROP TABLE im_archive_groups;
