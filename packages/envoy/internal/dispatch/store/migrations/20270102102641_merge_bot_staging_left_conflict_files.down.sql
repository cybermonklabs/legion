-- 20270102102641_merge_bot_staging_left_conflict_files.down.sql
--
-- The rollback an operator runs by hand: the two columns. An untold conflict departure then lists
-- the files of its test, split at ", ", with no count. Run it only against a build that does not
-- read the columns.
alter table merge_bot_staging_left drop column files, drop column file_count;
