-- 20261230231800_merge_window_repairs_read_owed.down.sql
--
-- The rollback an operator runs by hand: the column. The release before then owes each repair row
-- whatever wrote it. Run it only against a build that does not read the column.
alter table merge_window_repairs drop column read_owed;
