-- 20261202165325_legion_fences.up.sql — the Legion fence: the record of each daemon project's fence,
-- what each server process registers of it, and the trigger that keeps a build that does not check
-- it from starting once a fence stands.
--
-- dispatch://INFRA-7307: a write of a Legion daemon names its epoch (Legion-Epoch), and Dispatch
-- refuses an epoch below the fence of the daemon's project with 409 STALE_EPOCH, before the write
-- has any effect and again before each transaction of it commits (internal/dispatch/legion/fence.go,
-- TransactionStep). A new daemon leader raises the fence to its epoch (legion.RaiseFence).
--
-- legion_fences is one row for each project whose fence a raise set, and legion.RaiseFence is its
-- only writer: the epoch the fence stands at (from 1), when the raise that set it committed its
-- transaction, and the session that raised it. No row is a fence of 0. A row goes with nothing: a
-- project keeps its fence as long as it exists.
--
-- server_processes (migration 0135) gains fence_protocol: 1 for a process whose build checks the
-- fence (processes.FenceProtocol, which processes.admit writes), and 0, the default, for a row of a
-- build before this one, which names its columns in every insert and select it makes on the table
-- and so never names this one. A raise answers 503 FENCE_NOT_CHECKED while any row reads 0, live or
-- not yet pruned (processes.EarlierFenceBuilds).
--
-- legion_fence_activation, the function of the trigger server_processes_legion_fence_activation, runs
-- for each row an insert makes at fence_protocol 0, BEFORE INSERT. Postgres fires a BEFORE INSERT
-- trigger for `insert ... on conflict ... do update` too, whether or not the row exists, so it runs
-- for an earlier build's registration (its admit) and for each return of its lapsed or pruned row
-- (its heartbeat's admit) alike, and this relies on that. It refuses, with an errcode of its own in
-- the class LF, which no SQLSTATE of PostgreSQL's takes:
--
--   - LF001, a transaction at an isolation level other than read committed, whatever the fences
--     are: at repeatable read or serializable its read of legion_fences below would read the
--     transaction's snapshot, which can be older than a raise that committed while it waited for the
--     activation lock. No deployment runs another level, so this fails closed and costs nothing.
--   - LF002, a row while legion_fences holds any fence, named in the message: a process of a build
--     that does not check the fence would commit a deposed daemon's writes. A build registers its
--     process before it serves (cmd/dispatch's startRegistry), so such a build cannot start once a
--     fence stands, and the trigger is the database's, so it binds the earlier build too.
--
-- Before that read it takes the fence's activation lock exclusively: a transaction advisory lock of
-- its own (two keys, 0x46454E41 "FENA" and 0, legion.FenceActivationNamespace and
-- legion.FenceActivationKey), which every raise takes shared before it reads server_processes. So a
-- registration of an earlier build and a raise cannot both pass on what the other has not
-- committed: the registration waits for each raise that holds the lock and then reads the fence it
-- committed, a raise waits for a registration that holds it and then reads its row, and raises of
-- two projects do not wait on each other. The read is a statement after the lock, which at read
-- committed reads what committed during the wait. Only raises hold the lock shared, and each bounds
-- each of its own lock waits at 5 seconds (lock_timeout), so a registration waits for it about that
-- long at most, as the owner lock gate's registration (migration 20261115200014) is bounded at 5.
--
-- Every name in the function is written with its schema, and every function it calls with
-- pg_catalog: it runs under the caller's search_path, and a login that can create objects in schema
-- public must not be able to put a name of its own ahead of these.
--
-- The release before this one never reads legion_fences or fence_protocol, and while no fence
-- stands, which is until this build raises one, the trigger refuses none of its rows: so the two
-- run against this schema at once (cmd/dispatch/README.md, "Database migrations", "Two builds at
-- once"). Rolled back to that release with a fence standing, its boot is refused at its
-- registration, which is the point; delete every row of legion_fences first to roll back.
--
-- Locks: the new table's foreign key takes projects SHARE ROW EXCLUSIVE, the ALTER takes
-- server_processes ACCESS EXCLUSIVE for the catalog write alone (a constant default rewrites no
-- row), and the CREATE TRIGGER takes it SHARE ROW EXCLUSIVE, until the commit; server_processes
-- takes a write only at a process's boot and on its heartbeat, so a write waits for an instant.
create table public.legion_fences (
  project_key text primary key references public.projects(key),
  epoch bigint not null check (epoch >= 1),
  raised_at timestamptz not null default now(),
  raised_by text not null check (btrim(raised_by) <> '')
);

alter table public.server_processes
  add column fence_protocol smallint not null default 0;

create function public.legion_fence_activation() returns trigger language plpgsql as $$
declare
  isolation_level text := pg_catalog.current_setting('transaction_isolation');
  first_project text;
  first_epoch bigint;
  fences bigint;
begin
  if isolation_level <> 'read committed' then
    raise exception using
      errcode = 'LF001',
      message = pg_catalog.format(
        'server_processes: a process of a build that does not check the Legion fence (fence_protocol 0) '
        'registers only at read committed, and this transaction runs at %s', isolation_level);
  end if;
  perform pg_catalog.pg_advisory_xact_lock(1178947137, 0);
  select f.project_key, f.epoch, pg_catalog.count(*) over ()
  into first_project, first_epoch, fences
  from public.legion_fences f
  order by f.project_key
  limit 1;
  if found then
    raise exception using
      errcode = 'LF002',
      message = pg_catalog.format(
        'server_processes: a process of a build that does not check the Legion fence (fence_protocol 0) '
        'cannot register while a fence stands: %s project(s) hold one, the first the fence of %s at epoch %s; '
        'stop that build, and start one that checks the fence',
        fences, first_project, first_epoch);
  end if;
  return new;
end $$;

create trigger server_processes_legion_fence_activation before insert on public.server_processes
  for each row when (new.fence_protocol = 0) execute function public.legion_fence_activation();
