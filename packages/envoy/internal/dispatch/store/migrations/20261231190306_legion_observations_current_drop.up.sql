-- 20261231190306_legion_observations_current_drop.up.sql
--
-- Drops the trigger that copied each insert into legion_observations to legion_current
-- (20261117022936, 20261222194300), and its function. The Legion state intake writes both tables
-- itself. Both tables, their rows and their reads stay.
--
-- This runs only once a release whose intake writes legion_current has shipped and no earlier build
-- runs. An earlier build relies on the trigger: beside this schema it adds to the history, leaves
-- legion_current as it was and reports no error, so the board shows old states. That release is
-- therefore the oldest one to roll back to. There is no .down.sql.
--
-- Dropping the trigger takes ACCESS EXCLUSIVE on legion_observations alone, for a change of the
-- catalog. It waits for the open reads and writes of that table, and later ones queue behind it, so
-- lock_timeout bounds each try, and the runner tries again.
set local lock_timeout = '500ms';

drop trigger legion_observations_current on public.legion_observations;

-- The removed trigger was the function's only caller.
-- squawk-ignore ban-drop-function
drop function public.legion_observations_current();
