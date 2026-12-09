-- 20261202050203_dependency_lock_protocol.up.sql
-- An earlier build's boot is seen at its dashboard publish or, if it has no dashboard, at
-- registration. The arrival waits for dependency writes that found no earlier build to finish.
-- A dependency write beside an earlier build uses that build's locks as well as its own.
--
-- The last release names the columns in its inserts and selects on both tables. It leaves the new
-- columns at their constant default, 0, which rewrites no row, and this build writes 1. The
-- arrival triggers run BEFORE INSERT, including on a publish or registration that uses ON CONFLICT
-- and on a heartbeat that writes back a lapsed registration.
--
-- An arrival takes the dependency lock gate exclusively (two keys, 0x44455047 "DEPG" and 0,
-- advisorystore.DependencyLockGateNamespace and advisorystore.DependencyLockGateKey), and stamps the mark. When
-- the fleet read finds no earlier build, a dependency write tries that gate shared, without
-- waiting. A failed try means an arrival holds the gate or is queued for it. After a grant, a
-- second fleet read sees any arrival that committed between the first read and the try. The gate
-- stays held to transaction end, so any arrival that starts after the grant waits.
--
-- An earlier process counts while its row has heartbeated within processes.PruneAge (ten minutes),
-- or its arrival mark is younger than an hour. The mark covers the time between publishing the
-- dashboard and registering, and is seeded from an earlier publish that predates the trigger.
--
-- The functions use schema-qualified names because they run under the caller's search_path.
-- On rollback to an earlier release, the columns, mark and triggers stay. Arrivals still take the
-- gate and stamp the mark; the earlier build's writes neither hold the gate nor read the mark.
--
-- Each ALTER takes ACCESS EXCLUSIVE for the catalog write, and each CREATE TRIGGER takes SHARE
-- ROW EXCLUSIVE, until commit. The migration runner bounds the lock wait.
alter table public.server_processes
  add column dependency_lock_protocol integer not null default 0;

alter table public.dashboard_builds
  add column dependency_lock_protocol integer not null default 0;

create table public.dependency_lock_earlier_mark (
  singleton boolean primary key default true check (singleton),
  seen_at timestamptz not null
);

-- A dashboard that was published before this migration made no arrival. Every existing row reads
-- protocol 0, so seed the mark at the most recent publish still within store.DependencyLockMarkWindow.
insert into public.dependency_lock_earlier_mark (singleton, seen_at)
select true, pg_catalog.max(last_started_at) from public.dashboard_builds
where dependency_lock_protocol = 0
having pg_catalog.max(last_started_at) > pg_catalog.now() - interval '1 hour';

-- The mark only moves forward: two arrivals take the gate in sequence, but the second transaction
-- may have started before the first. A publish waits as long as its own deadline allows. A
-- registration holds the registry's lock while it waits, and every process's heartbeat needs that
-- lock, so the trigger bounds the registration's wait at 5 seconds (55P03, lock_not_available).
-- A lapsed registration that returns on a heartbeat also has the heartbeat's own 2-second bound.
create function public.dependency_lock_earlier_arrival() returns trigger language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1145393223, 0);
  insert into public.dependency_lock_earlier_mark (singleton, seen_at) values (true, pg_catalog.now())
  on conflict (singleton) do update
    set seen_at = greatest(public.dependency_lock_earlier_mark.seen_at, excluded.seen_at);
  return new;
end $$;

create function public.dependency_lock_earlier_registration() returns trigger language plpgsql
set lock_timeout = '5s' as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(1145393223, 0);
  insert into public.dependency_lock_earlier_mark (singleton, seen_at) values (true, pg_catalog.now())
  on conflict (singleton) do update
    set seen_at = greatest(public.dependency_lock_earlier_mark.seen_at, excluded.seen_at);
  return new;
end $$;

create trigger dashboard_builds_dependency_lock_earlier_arrival before insert on public.dashboard_builds
  for each row when (new.dependency_lock_protocol = 0) execute function public.dependency_lock_earlier_arrival();

create trigger server_processes_dependency_lock_earlier_arrival before insert on public.server_processes
  for each row when (new.dependency_lock_protocol = 0) execute function public.dependency_lock_earlier_registration();

-- EarlierDependencyLockFleet supplies both windows. Its second read starts after the shared try,
-- so under READ COMMITTED it sees the mark of an arrival that committed before the grant.
create function public.dependency_lock_fleet_read(row_window_secs double precision, mark_window_secs double precision)
returns boolean
language sql volatile as $$
  select exists (
      select from public.server_processes
      where dependency_lock_protocol = 0
        and heartbeat_at > pg_catalog.now() - pg_catalog.make_interval(secs => row_window_secs))
    or exists (
      select from public.dependency_lock_earlier_mark
      where seen_at > pg_catalog.now() - pg_catalog.make_interval(secs => mark_window_secs))
$$;
