-- Run by hand, after the image is rolled back past this migration: the release before reads none
-- of these tables.
drop table ci_repair_open;
drop table ci_repair_allowances;
drop table ci_repair_calls;
