-- Run by hand, after the image is rolled back past this migration: the release before reads none of
-- the table.
drop table ci_lane_head_kind_holds;
delete from schema_migrations where version = 20261230080600;
