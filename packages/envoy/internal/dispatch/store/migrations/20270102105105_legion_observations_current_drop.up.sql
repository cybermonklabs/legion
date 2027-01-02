-- 20270102105105_legion_observations_current_drop.up.sql
--
-- Drops the trigger that copied each insert into legion_observations to legion_current
-- (20261117022936, 20261222194300), and its function. The Legion state intake writes both tables
-- itself. Both tables, their rows and their reads stay.
--
-- Apply only after every intake writes both tables directly. Before rolling back to a build
-- that only appends history, run the matching .down.sql to restore the trigger and its function.
-- Otherwise that build silently leaves the board stale.
--
-- Dropping the trigger takes ACCESS EXCLUSIVE on legion_observations alone, for a change of the
-- catalog. It waits for the open reads and writes of that table, and later ones queue behind it, so
-- lock_timeout bounds each try, and the runner tries again.
set local lock_timeout = '500ms';

drop trigger legion_observations_current on public.legion_observations;

-- The removed trigger was the function's only caller.
-- squawk-ignore ban-drop-function
drop function public.legion_observations_current();
