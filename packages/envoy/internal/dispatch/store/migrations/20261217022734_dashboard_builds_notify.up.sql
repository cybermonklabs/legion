-- 20261217022734_dashboard_builds_notify.up.sql
--
-- The registry tells every server process when a process of a dashboard build joins or leaves it,
-- so each process can tell the open pages of another build, at once, which one build the fleet
-- now serves (api.runDashboardBuildWatch, GET /ws/live's update_available frame), and close their
-- sockets once that build retires, with no poll of the registry.
--
-- A leaving: the statement trigger 20261130115613_dashboard_builds_last_live made already runs on
-- every delete from server_processes: Deregister's, as a process stops, and the prune's, which
-- removes the row of a process gone without one once its heartbeat is ten minutes old
-- (processes.PruneAge). Its function now also notifies dispatch_dashboard_builds
-- (api.DashboardBuildsChannel), with an empty payload, when the deleted rows hold a process that
-- served a dashboard build: the prune's pass over a registry with nothing lapsed deletes no row and
-- sends nothing, and neither does the delete of a process that serves no dashboard. It must be the
-- database that notifies, not the process: during a roll the process that leaves is of the release
-- before this one, which knows nothing of the channel.
--
-- A joining: a new row trigger, server_processes_dashboard_build_joined, notifies the same channel
-- for each row a registration (processes.Register) inserts with a dashboard build; the heartbeat's
-- update and the registration's own conflict update insert no row and send nothing. It tells a
-- process that started while no other was live - a deploy that stops the old process before the
-- new one registers - that the fleet now serves one build, which its watch read before it
-- registered as no build at all, so it sets its timer for that build's retirement then.
-- Notifications go out at the statement's commit, and Postgres sends one of several identical ones
-- a transaction makes.
--
-- A create or replace of a function takes no lock on server_processes or dashboard_builds, and the
-- delete trigger keeps calling the function by name; `create trigger` takes SHARE ROW EXCLUSIVE on
-- server_processes, a few rows, for the migration's short transaction, so a heartbeat waits behind
-- it. The release before this one inserts its registry row the same way, and its rows are told as
-- this release's are. Rolling back past it is an image rollback alone: an earlier release listens
-- on no such channel, and Postgres drops a notification nobody listens on.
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

create function dashboard_builds_joined() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_dashboard_builds', '');
  return null;
end;
$$;

create trigger server_processes_dashboard_build_joined
  after insert on server_processes
  for each row when (new.dashboard_build <> '')
  execute function dashboard_builds_joined();
