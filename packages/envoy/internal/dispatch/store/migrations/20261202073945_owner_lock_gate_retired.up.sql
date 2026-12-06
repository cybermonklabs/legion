-- owner: platform
-- Refuse protocol-0 builds at registration and publish, and retire the owner lock gate.
-- Protocol-1 releases still publish and register, and still call owner_lock with the old
-- signature and result columns, so an image rollback to a protocol-1 release needs no SQL.
-- The migration locks both small fleet tables against writes until commit. Dropping a trigger
-- takes its table's ACCESS EXCLUSIVE lock; dropping the old mark table takes its own.
lock table public.server_processes, public.dashboard_builds in share row exclusive mode;

-- A process with a lapsed heartbeat can try to register again and keeps serving even if that
-- registration fails. Wait out processes still in the registry for the prune age (10 minutes)
-- plus the old mark window (1 hour). A late prune or deregistration stamps the dashboard build
-- when the row is actually deleted (20261130115613), so wait an hour after that as well.
-- Keep the predicates in the census in step with these.
-- The guard is a function the migration selects and drops, not a DO block: a DO block takes the
-- table-size exemption and the bounded-write admission from every later migration pending in the
-- same deploy (pgmigrate's takesLaterExemptions), a type migration among them.
create function public.owner_lock_gate_retirement_refuse() returns void language plpgsql as $guard$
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
  ) as blocking;
  if blockers is not null then
    raise exception using
      message = 'cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.' ||
        E'\n' || blockers ||
        E'\nStop those processes and boot again after the latest window end shown above.';
  end if;
end $guard$;

select public.owner_lock_gate_retirement_refuse();

drop function public.owner_lock_gate_retirement_refuse();

drop trigger dashboard_builds_owner_lock_legacy_arrival on public.dashboard_builds;
drop trigger server_processes_owner_lock_legacy_arrival on public.server_processes;
drop function public.owner_lock_legacy_arrival();
drop function public.owner_lock_legacy_registration();

create function public.owner_lock_protocol_refused() returns trigger language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses owner-lock protocol 0; use legion-envoy-v32.1.0 or later', tg_table_name);
end $$;

-- Keep default 0 so the trigger sees an earlier build even when it omits the protocol. The
-- BEFORE INSERT triggers also catch upserts before conflict handling, and leave history alone.
create trigger dashboard_builds_owner_lock_protocol_refused before insert on public.dashboard_builds
  for each row when (new.owner_lock_protocol = 0) execute function public.owner_lock_protocol_refused();

create trigger server_processes_owner_lock_protocol_refused before insert on public.server_processes
  for each row when (new.owner_lock_protocol = 0) execute function public.owner_lock_protocol_refused();

-- Exclusive and shared take each hash once in hash order and return one row. Try visits the
-- keys in caller order and returns a row for each lock it took. The old window arguments are
-- unused, and the old fleet flag is always false.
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

drop function public.owner_lock_fleet(double precision, double precision);
drop function public.owner_lock_fleet_read(double precision, double precision);
drop table public.owner_lock_legacy_mark;
