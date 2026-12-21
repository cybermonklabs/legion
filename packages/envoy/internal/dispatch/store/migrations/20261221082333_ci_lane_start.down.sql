-- Run by hand, after the image is rolled back past this migration: the release before reads
-- neither table.
drop table ci_lane_start_heads;
drop table ci_lane_start;
