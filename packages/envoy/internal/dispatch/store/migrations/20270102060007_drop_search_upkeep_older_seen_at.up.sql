-- 20270102060007_drop_search_upkeep_older_seen_at.up.sql: search_upkeep_state loses the time at which a server of a release
-- without search upkeep last registered.
--
-- The trigger that wrote it went with the older search upkeep, and no release at or above the rollback floor reads it.
--
-- No .down.sql: no release at or above the rollback floor needs the column.
set local lock_timeout = '1s';

-- squawk-ignore ban-drop-column
alter table public.search_upkeep_state drop column older_seen_at;
