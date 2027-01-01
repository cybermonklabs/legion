-- 20270101101040_merge_bot_staging_left_unproven_check.down.sql
--
-- The rollback an operator runs by hand: the column. A departure for an unproven check of its issue
-- is then told as a failed test. Run it only against a build that does not read the column.
alter table public.merge_bot_staging_left drop column unproven_check;
