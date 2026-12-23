-- Run by hand, after the image is rolled back past this migration: the release before reads
-- neither table and neither column.
alter table ci_check_suites drop column created_at;
alter table ci_check_runs drop column check_suite_created_at;
drop table ci_lane_head_holds;
drop table ci_lane_covers;
drop table ci_lane_controls;
