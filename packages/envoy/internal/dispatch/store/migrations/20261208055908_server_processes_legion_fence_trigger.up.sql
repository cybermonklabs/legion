-- 20261208055908_server_processes_legion_fence_trigger.up.sql — the Legion fence's trigger on
-- `server_processes`, server_processes_legion_fence_activation, which runs
-- public.legion_fence_activation() (20261202165325) before each row an insert makes, also an
-- `insert ... on conflict ... do update` whose row exists. The function lets through at once a row
-- whose process registered its fence protocol in server_process_fence_protocols, and refuses any
-- other at an isolation level other than read committed (LF001) or while a fence stands (LF002),
-- after it takes the fence's activation lock exclusively; 20261202165325's header gives the whole
-- reason.
--
-- The trigger is a migration of its own, after 20261202165325, so the statement that locks
-- server_processes, which Dispatch reads on every page and every process writes on its heartbeat,
-- is the one statement of its transaction and runs under a bound of its own: 20261202165325 creates
-- the tables and the function, which lock no existing table but projects.
--
-- Locks and pre-deploy census: every statement here is a `set` or a `create or replace trigger`,
-- so the pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit`
-- (catalog-only: no row of any existing table is read or rewritten). `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `server_processes` alone (waits for writers only, never for
-- readers), under a 500ms `lock_timeout`. While its lock request waits for a writer already in
-- flight, a heartbeat or a registration, every later writer of `server_processes` queues behind
-- it. The bound keeps that queue to half a second; then the runner rolls the attempt back and
-- applies the migration again.
set local lock_timeout = '500ms';

create or replace trigger server_processes_legion_fence_activation before insert on public.server_processes
  for each row execute function public.legion_fence_activation();
