-- replaces: 20261115200014_owner_lock_legacy_gate.up.sql sha256:4b70be8aa90510585ebfb3a70d02ce94a4318f26faa0c296ff261d191817c2b5
-- replaces: 20261115200014_owner_lock_legacy_gate.up.sql sha256:8f5864e52ae12e8b8804e6f92c24c9a992ca9607c3ecf8eaf073a603c7828736
-- replaces: 20261115200014_owner_lock_legacy_gate.up.sql sha256:be3d6c2bbb4a8f06c4b3fe4ffac1daceb333ff35c2b08e15ef5c91944658808f
-- replaces: 20261115200014_owner_lock_legacy_gate.up.sql sha256:6845b74b149bcea650d00223e04514f474e136d2dfdf9ba7f19970c1645506ee
alter table public.dashboard_builds
  add column owner_lock_protocol integer not null default 0;

create table public.owner_lock_legacy_mark (
  singleton boolean primary key default true check (singleton),
  seen_at timestamptz not null
);

-- An earlier build whose dashboard publish committed before this migration ran made no arrival:
-- its insert came before the trigger below. Every row of dashboard_builds reads 0 here, the column
-- having just been added, so the newest last_started_at among them is when an earlier build last
-- booted, and the mark starts there when that is within the mark's window
-- (store.OwnerLockMarkWindow, an hour, spelled again here). A database no build has published to,
-- as every test's is, starts with no mark.
insert into public.owner_lock_legacy_mark (singleton, seen_at)
select true, pg_catalog.max(last_started_at) from public.dashboard_builds
where owner_lock_protocol = 0
having pg_catalog.max(last_started_at) > pg_catalog.now() - interval '1 hour';

-- The mark only moves forward: two arrivals take the gate one after the other, and the second's
-- transaction may have started before the first's.
--
-- owner_lock_legacy_arrival, a publish's, waits for the gate as long as the publish lets it: every
-- earlier build bounds its publish at 60 seconds and ends its boot when it fails.
-- owner_lock_legacy_registration, a registration's, is the same with its wait for the gate bounded
-- at 5 seconds (lock_timeout, restored as the function returns), after which the insert fails with
-- 55P03 lock_not_available. A registration holds the registry's lock (processes.registryLock)
-- while it waits, and every process's heartbeat takes that lock within a 2 second bound of its
-- own, so a longer wait would stop every heartbeat of the fleet toward the 15 second live window.
-- An earlier build's fresh registration that fails ends its process (its main exits 1), and the
-- return of its lapsed row, bounded at 2 seconds by that heartbeat's own bound, is logged and
-- tried again at its next heartbeat.
create function public.owner_lock_legacy_arrival() returns trigger language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1331121735, 0);
  insert into public.owner_lock_legacy_mark (singleton, seen_at) values (true, pg_catalog.now())
  on conflict (singleton) do update
    set seen_at = greatest(public.owner_lock_legacy_mark.seen_at, excluded.seen_at);
  return new;
end $$;

create function public.owner_lock_legacy_registration() returns trigger language plpgsql
set lock_timeout = '5s' as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1331121735, 0);
  insert into public.owner_lock_legacy_mark (singleton, seen_at) values (true, pg_catalog.now())
  on conflict (singleton) do update
    set seen_at = greatest(public.owner_lock_legacy_mark.seen_at, excluded.seen_at);
  return new;
end $$;

create trigger dashboard_builds_owner_lock_legacy_arrival before insert on public.dashboard_builds
  for each row when (new.owner_lock_protocol = 0) execute function public.owner_lock_legacy_arrival();

create trigger server_processes_owner_lock_legacy_arrival before insert on public.server_processes
  for each row when (new.owner_lock_protocol = 0) execute function public.owner_lock_legacy_registration();

-- The fleet read, which owner_lock_fleet makes twice. Volatile, the default, written out because
-- the second read rests on it: under READ COMMITTED a volatile function takes a snapshot of its
-- own for its statement rather than reading under its caller's, so the read owner_lock_fleet
-- makes after its try sees a mark an arrival committed between its first read and the try.
create function public.owner_lock_fleet_read(legacy_window_secs double precision, mark_window_secs double precision)
returns boolean
language sql volatile as $$
  select exists (
      select from public.server_processes
      where owner_lock_protocol = 0
        and heartbeat_at > pg_catalog.now() - pg_catalog.make_interval(secs => legacy_window_secs))
    or exists (
      select from public.owner_lock_legacy_mark
      where seen_at > pg_catalog.now() - pg_catalog.make_interval(secs => mark_window_secs))
$$;

-- Volatile, as a plpgsql function is unless it says otherwise: under READ COMMITTED each of its
-- statements reads under a snapshot taken when that statement starts, so its second fleet read, a
-- statement of its own after the try, sees a mark an arrival committed between the first read and
-- the try.
--
-- The gate is only tried, never waited for. A try fails while an arrival holds the gate or waits
-- for it: Postgres grants no conditional request that conflicts with a request already queued
-- (lock.c, LockAcquireExtended, which checks the queue's wait mask before the granted locks). A
-- failed try answers that an earlier build is in the fleet, so the transaction takes the owners'
-- rows as it does beside one, and no writer queues behind an arrival: an arrival waits only for
-- the transactions that held the gate when it asked for it.
create function public.owner_lock_fleet(legacy_window_secs double precision, mark_window_secs double precision)
returns boolean
language plpgsql as $$
begin
  if public.owner_lock_fleet_read(legacy_window_secs, mark_window_secs) then
    return true;
  end if;
  if not pg_catalog.pg_try_advisory_xact_lock_shared(1331121735, 0) then
    return true;
  end if;
  return public.owner_lock_fleet_read(legacy_window_secs, mark_window_secs);
end $$;

-- lock_mode 'exclusive' and 'shared' take the lock of every key, deduplicated by its hashtext and
-- in that hash's order, so two transactions take any two keys in one order, and answer one row;
-- 'try' tries each key in the order given without waiting and answers a row for each it took.
-- Every row carries the fleet read.
create function public.owner_lock(lock_mode text, lock_namespace integer, lock_keys text[],
    legacy_window_secs double precision, mark_window_secs double precision)
returns table (locked_key text, legacy_fleet boolean)
language plpgsql as $$
declare
  key_hash integer;
begin
  if lock_mode not in ('exclusive', 'shared', 'try') then
    raise exception 'owner_lock: no lock mode %', lock_mode;
  end if;
  legacy_fleet := public.owner_lock_fleet(legacy_window_secs, mark_window_secs);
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
