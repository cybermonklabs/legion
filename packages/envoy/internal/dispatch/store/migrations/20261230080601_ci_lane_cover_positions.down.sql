-- Run by hand, after the image is rolled back past this migration: the release before reads neither
-- column.
alter table ci_lane_covers drop column stream_seq, drop column stream_epoch;
delete from schema_migrations where version = 20261230080601;
