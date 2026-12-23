-- 20261130115613_dashboard_builds_last_live.up.sql
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:d80fabf7c2ed0b06bb96e73abf0ec764cd7733d0c37f100aba4a46ad579df934
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:ac3a60ae36fcd6f122e3ffad619b8fd5b63d2b6d8586e32a80f68398d03c66c7
--
-- Each dashboard build records when a server process of it last left the registry, so Dispatch can
-- tell how long ago the fleet last served a build other than the one it serves now: a live socket
-- of a page of another build is closed as retired only an hour after that (api.retiredBuild,
-- packages/envoy/internal/dispatch/api/doc.go, `GET /ws/live`, retired dashboard builds). The
-- registry keeps no row of a process that has gone: Deregister deletes it, and the prune deletes
-- the row of a process gone without one once its heartbeat is ten minutes old (processes.PruneAge).
-- The build's row of dashboard_builds says only when a process of it first and last started
-- (first_started_at, last_started_at). So without this a rollout stopped halfway and undone leaves
-- no record of when the build it took back last served.
--
--   last_live_at   when a row of a process serving this build last left server_processes, on the
--                  database's clock: the deregistration of a process that stopped, or the prune of
--                  one that died, which comes ten minutes or more after its last heartbeat and so
--                  stamps it later than it left, never earlier. Never moved back. Null for a build
--                  no process of has left since this migration.
--
-- A statement trigger over the deleted rows rather than a row trigger, as
-- 20261117025906_refs_forms_delete_trigger's: the prune deletes every lapsed row in one
-- statement, and each build is stamped once for it. It fires for the release before this one too,
-- whose Deregister and prune delete the same rows, so a build of either release that leaves
-- during the roll is stamped. That release names its columns in every statement on
-- dashboard_builds and never reads this one, so the two roll side by side
-- (`internal/dispatch/store/README.md`).
--
-- A plain nullable add with no default is a catalog change that rewrites no row, under
-- dashboard_builds' ACCESS EXCLUSIVE for milliseconds; create trigger takes SHARE ROW EXCLUSIVE
-- on server_processes, a few rows, which waits for a heartbeat in flight and holds back the next
-- for as long as it waits, under pgmigrate.LockTimeout. Rolling back past it is an image rollback
-- alone: the column left behind is read by nothing, and the trigger only writes it.
--
-- The migration refuses no row.
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:5a23de3985606ee5f68637f416408bf4472c78421b31c5fbd581d69ddc812cb4
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:78386febb20767451b3ee4c413081cbb443203ec629a27c02839376c4287b442
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:c43ce968c1d93102f5d49ce2a23d38dcf2e0383ea4b66e8860035fbc4970a85e
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:b90d85a59fd232c461159c708fe253b2888c0827a47dc26073db392a53a0d27f
alter table dashboard_builds add column last_live_at timestamptz;

create function dashboard_builds_last_live() returns trigger language plpgsql as $$
begin
  update dashboard_builds b set last_live_at = greatest(b.last_live_at, now())
  from (select distinct dashboard_build from gone where dashboard_build <> '') left_registry
  where b.build = left_registry.dashboard_build;
  return null;
end;
$$;

create trigger server_processes_last_live after delete on server_processes
  referencing old table as gone
  for each statement execute function dashboard_builds_last_live();

