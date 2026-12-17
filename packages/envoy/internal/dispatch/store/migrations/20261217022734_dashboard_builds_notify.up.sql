-- 20261217022734_dashboard_builds_notify.up.sql
--
-- The registry tells every server process when a process of a dashboard build leaves it, so each
-- process can tell the open pages of another build, at once, which one build the fleet now serves
-- (api.runDashboardBuildWatch, GET /ws/live's update_available frame), and close their sockets
-- once that build retires, with no poll of the registry.
--
-- The statement trigger 20261130115613_dashboard_builds_last_live made already runs on every
-- delete from server_processes: Deregister's, as a process stops, and the prune's, which removes
-- the row of a process gone without one once its heartbeat is ten minutes old (processes.PruneAge).
-- Its function now also notifies dispatch_dashboard_builds (api.DashboardBuildsChannel), with an
-- empty payload, when the deleted rows hold a process that served a dashboard build: the prune's
-- pass over a registry with nothing lapsed deletes no row and sends nothing, and neither does the
-- delete of a process that serves no dashboard. The notification goes out at the delete's commit.
--
-- It must be the database that notifies, not the process: during a roll the process that leaves is
-- of the release before this one, which knows nothing of the channel. The trigger fires for its
-- Deregister and its prune as for this release's.
--
-- A create or replace of a function takes no lock on server_processes or dashboard_builds, and the
-- trigger keeps calling the function by name. Rolling back past it is an image rollback alone: an
-- earlier release listens on no such channel, and Postgres drops a notification nobody listens on.
create or replace function dashboard_builds_last_live() returns trigger language plpgsql as $$
begin
  update dashboard_builds b set last_live_at = greatest(b.last_live_at, now())
  from (select distinct dashboard_build from gone where dashboard_build <> '') left_registry
  where b.build = left_registry.dashboard_build;
  if exists (select from gone where dashboard_build <> '') then
    perform pg_notify('dispatch_dashboard_builds', '');
  end if;
  return null;
end;
$$;
