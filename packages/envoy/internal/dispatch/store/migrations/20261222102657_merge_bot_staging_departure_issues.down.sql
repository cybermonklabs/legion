-- 20261222102657_merge_bot_staging_departure_issues.down.sql
--
-- The rollback an operator runs by hand: the column. An unknown or stalled ending whose notice is
-- not told yet then tells each member's staged claim, not the claim saved at its ending. Run it
-- only against a build that does not read the column.
alter table merge_bot_stagings drop column departure_issues;
