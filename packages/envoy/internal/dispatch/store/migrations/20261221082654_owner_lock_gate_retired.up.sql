-- owner: platform
-- replaces: 20261221082654_owner_lock_gate_retired.up.sql sha256:3a6efc1839a93e975077e21c195a76aef9d523c34847eda233176c06a5531543
-- Refuse protocol-0 builds at registration and publish, and retire the owner lock gate.
-- Protocol-1 releases still publish and register, and still call owner_lock with the old
-- signature and result columns, so an image rollback to a protocol-1 release needs no SQL.
-- The last release's api.retiredBuild SELECT reads dashboard_builds then server_processes in
-- ACCESS SHARE. Its Deregister/prune DELETE takes server_processes then updates dashboard_builds
-- through server_processes_last_live in ROW EXCLUSIVE (20261130115613). SHARE ROW EXCLUSIVE
-- permits the reader and follows the writer's order. Keep the existing protocol-0 WHEN triggers
-- and replace their functions below, so no statement needs ACCESS EXCLUSIVE or a lock upgrade.
-- A heartbeat's UPDATE waits behind the migration while its SELECT's ACCESS SHARE remains
-- compatible; its 2-second transaction timeout and next 5-second beat still apply.
lock table public.server_processes, public.dashboard_builds in share row exclusive mode;

-- A process with a lapsed heartbeat can try to register again and keeps serving even if that
-- registration fails. Wait out processes still in the registry for the prune age (10 minutes)
-- plus the old mark window (1 hour). A late prune or deregistration stamps the dashboard build
-- when the row is actually deleted (20261130115613), so wait an hour after that as well. A build
-- that has published and not registered yet writes owners under the owner's row alone
-- (20261115200014), so wait an hour after a publish that no departure has followed.
do $guard$
declare
  blockers text;
begin
  select pg_catalog.string_agg(description, E'\n' order by window_ends, description)
    into blockers
  from (
    select pg_catalog.format('server_processes instance %s (commit %L, heartbeat_at %s): window ends %s',
        instance, commit, heartbeat_at, heartbeat_at + interval '70 minutes') as description,
      heartbeat_at + interval '70 minutes' as window_ends
    from public.server_processes
    where owner_lock_protocol = 0 and heartbeat_at > pg_catalog.now() - interval '70 minutes'
    union all
    select pg_catalog.format('dashboard_builds build %L (last_live_at %s): window ends %s',
        build, last_live_at, last_live_at + interval '1 hour'), last_live_at + interval '1 hour'
    from public.dashboard_builds
    where owner_lock_protocol = 0 and last_live_at > pg_catalog.now() - interval '1 hour'
    union all
    select pg_catalog.format('dashboard_builds build %L (last_started_at %s, no departure since): window ends %s',
        build, last_started_at, last_started_at + interval '1 hour'), last_started_at + interval '1 hour'
    from public.dashboard_builds
    where owner_lock_protocol = 0 and last_started_at > pg_catalog.now() - interval '1 hour'
      and (last_live_at is null or last_live_at < last_started_at)
  ) as blocking;
  if blockers is not null then
    raise notice using
      message = 'cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.' ||
        E'\n' || blockers ||
        E'\nStop those processes and boot again after the latest window end shown above.';
  end if;
end $guard$;

-- Keep both BEFORE INSERT ... WHEN (new.owner_lock_protocol = 0) triggers permanently: replacing
-- their functions needs no stronger table lock. Default 0 still catches an earlier build that
-- omits the protocol, including an upsert before conflict handling, without changing history.
create or replace function public.owner_lock_legacy_arrival() returns trigger language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name);
end $$;

-- This refusal takes no gate lock, writes no mark and needs no lock_timeout setting.
create or replace function public.owner_lock_legacy_registration() returns trigger language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)', tg_table_name);
end $$;

-- The previous release still passes the two window arguments and reads legacy_fleet, so the
-- arguments and the result columns stay.
create or replace function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
    legacy_window_secs double precision, mark_window_secs double precision)
returns table (locked_key text, legacy_fleet boolean)
language plpgsql as $$
declare
  key_hash integer;
begin
  if lock_mode not in ('exclusive', 'shared', 'try') then
    raise exception 'owner_lock: no lock mode %', lock_mode;
  end if;
  legacy_fleet := false;
  if lock_mode = 'try' then
    for locked_key in
      select listed.lock_key
      from pg_catalog.unnest(lock_keys) with ordinality as listed(lock_key, place)
      order by listed.place
    loop
      if pg_catalog.pg_try_advisory_xact_lock(lock_namespace, pg_catalog.hashtext(locked_key)) then
        return next;
      end if;
    end loop;
    return;
  end if;
  for key_hash in
    select distinct pg_catalog.hashtext(keyed.lock_key)
    from pg_catalog.unnest(lock_keys) as keyed(lock_key)
    order by 1
  loop
    if lock_mode = 'shared' then
      perform pg_catalog.pg_advisory_xact_lock_shared(lock_namespace, key_hash);
    else
      perform pg_catalog.pg_advisory_xact_lock(lock_namespace, key_hash);
    end if;
  end loop;
  return next;
end $$;

-- Keep owner_lock_fleet, owner_lock_fleet_read and owner_lock_legacy_mark unchanged for one
-- release. An in-flight call of the last release's owner_lock body can resume after this
-- migration commits and still needs all three objects. This build's owner_lock above uses none
-- of them. A later release drops them once this release is the last release (expand, then
-- contract).
