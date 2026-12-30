-- 20261202165325_legion_fences.up.sql — the Legion fence: the record of each daemon project's fence,
-- what each server process registers of it, and the function of the trigger that keeps a build that
-- does not check it from starting once a fence stands.
--
-- A write of a Legion daemon names its epoch (Legion-Epoch), and Dispatch refuses an epoch below
-- the fence of the daemon's project with 409 STALE_EPOCH, before the write has any effect and again
-- before each transaction opened on its context that wrote commits
-- (internal/dispatch/legion/fence.go, TransactionStep). A new daemon leader raises the fence to its
-- epoch (legion.RaiseFence).
--
-- legion_fences is one row for each project whose fence a raise set, and legion.RaiseFence is its
-- only writer: the epoch the fence stands at (from 1), when the raise that set it wrote it (holding
-- the gate, just before its commit), and the session that raised it. No row is a fence of 0. A row
-- goes with nothing: a project keeps its fence as long as it exists.
--
-- server_process_fence_protocols holds one row per server process of a build that registers
-- whether it checks the fence, keyed by its instance (server_processes.instance): fence_protocol, 1
-- for a process whose build checks the fence (processes.FenceProtocol). processes.admit takes the
-- process's own server_processes row for update, where there is one, and then writes this row, in
-- the same transaction as the server_processes row and before it, in a statement of its own, so
-- the trigger of migration 20261208055908 is sure to read it (a sibling CTE of the same statement
-- gives a BEFORE INSERT trigger no guaranteed order or visibility of the row it inserts, and a
-- prior statement does);
-- deregistration and prune delete both in one statement, the server_processes row first, so the
-- row lock keeps admission and prune in one lock order.
-- A server_processes row with no row here at 1 is a process of a build that does not check the
-- fence: a build before this one writes no row here. A raise to a higher epoch answers 503
-- FENCE_NOT_CHECKED while any such server_processes row stands, live or not yet pruned
-- (processes.EarlierFenceBuilds).
--
-- The table has no foreign key to server_processes: adding one takes SHARE ROW EXCLUSIVE on
-- server_processes, which waits on the heartbeats. Where an earlier build deletes a
-- server_processes row (its prune), that process's row here stays, and
-- processes.EarlierFenceBuilds ignores it, since it reads from server_processes rows.
--
-- legion_fence_activation is the function of the trigger server_processes_legion_fence_activation,
-- which migration 20261208055908_server_processes_legion_fence_trigger creates on server_processes,
-- BEFORE INSERT, for each row an insert makes. Postgres fires a BEFORE INSERT trigger for
-- `insert ... on conflict ... do update` too, whether or not the row exists, so it runs for an
-- earlier build's registration (its admit) and for each return of its lapsed or pruned row (its
-- heartbeat's admit) alike, and this relies on that. A row whose instance has a row in
-- server_process_fence_protocols at 1, which this build's admit wrote before the insert, it
-- returns at once, taking no lock. Any other row, a process that registered no fence protocol, it
-- refuses in two cases, each with an errcode of its own in the class LF, which no SQLSTATE of
-- PostgreSQL's takes, and lets in otherwise:
--
--   - LF001, a transaction at an isolation level other than read committed, whatever the fences
--     are: at repeatable read or serializable its read of legion_fences below would read the
--     transaction's snapshot, which can be older than a raise that committed while it waited for the
--     activation lock.
--   - LF002, a row while legion_fences holds any fence, named in the message: a process of a build
--     that does not check the fence would commit a deposed daemon's writes. A build registers its
--     process before it serves (cmd/dispatch's joinRegistry), so such a build cannot start once a
--     fence stands, and the trigger is the database's, so it binds the earlier build too.
--
-- Before that read it takes the fence's activation lock exclusively: a transaction advisory lock of
-- its own (two keys, 0x46454E41 "FENA" and 0, legion.FenceActivationNamespace and
-- legion.FenceActivationKey), which every raise to a higher epoch takes shared before it reads
-- server_processes. So a
-- registration of an earlier build and a raise cannot both pass on what the other has not
-- committed: the registration waits for each raise that holds the lock and then reads the fence it
-- committed, a raise waits for a registration that holds it and then reads its row, and raises of
-- two projects take it together, waiting on each other for it only where such a registration waits
-- for it between them: PostgreSQL queues a later raise's shared request behind that registration's
-- exclusive one. The read is a statement after the lock, which at read committed reads what
-- committed during the wait. Only raises hold the lock shared, each until its transaction ends. A
-- raise's lock_timeout of 5 seconds bounds each of its own lock waits, not how long it holds this
-- lock, so the registration's wait has no bound here.
--
-- Every table in the function is written with its schema, and every function it calls with
-- pg_catalog: it runs under the caller's search_path, and a login that can create objects in schema
-- public must not be able to put a table or function of its own ahead of these. Its type names
-- (text, bigint) and its operators are not qualified.
--
-- The release before this one never reads legion_fences or server_process_fence_protocols, and
-- while no fence stands, which is until this build raises one, the trigger refuses none of its rows
-- at read committed, the level a registration runs at in every deployment (another level is LF001):
-- so the two run against this schema at once (docs/site/src/content/docs/dispatch/server/
-- processes.md, "Two builds at once"). Rolled back to that release with a fence standing, its boot is refused at its
-- registration, which is the point; delete every row of legion_fences first to roll back.
--
-- Locks: the foreign key of legion_fences takes projects SHARE ROW EXCLUSIVE until the commit, and
-- neither server_process_fence_protocols, which has no foreign key, nor the function locks an
-- existing table. So the migration takes no lock on server_processes, which Dispatch reads on every
-- page; the trigger's own migration takes it SHARE ROW EXCLUSIVE under a 500 ms lock_timeout.
-- This migration runs under the same bound: while its lock request waits for a writer already in
-- flight, every later writer of projects queues behind it, a new issue among them, which takes its
-- number there. The bound keeps that queue to half a second; then the runner rolls the attempt back
-- and applies the migration again.
set local lock_timeout = '500ms';

create table public.legion_fences (
  project_key text primary key references public.projects(key),
  epoch bigint not null check (epoch >= 1),
  raised_at timestamptz not null default now(),
  raised_by text not null check (btrim(raised_by) <> '')
);

create table public.server_process_fence_protocols (
  instance uuid primary key,
  -- A protocol number, which counts the protocols one at a time and never nears int's range.
  -- squawk-ignore prefer-bigint-over-int
  fence_protocol integer not null
);

create function public.legion_fence_activation() returns trigger language plpgsql as $$
declare
  isolation_level text := pg_catalog.current_setting('transaction_isolation');
  first_project text;
  first_epoch bigint;
  fences bigint;
begin
  if exists (
    select from public.server_process_fence_protocols p
    where p.instance = new.instance and p.fence_protocol = 1
  ) then
    return new;
  end if;
  if isolation_level <> 'read committed' then
    raise exception using
      errcode = 'LF001',
      message = pg_catalog.format(
        'server_processes: a process of a build that does not check the Legion fence (it registered no fence protocol) '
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
        'server_processes: a process of a build that does not check the Legion fence (it registered no fence protocol) '
        'cannot register while a fence stands: %s project(s) hold one, the first the fence of %s at epoch %s; '
        'stop that build, and start one that checks the fence',
        fences, first_project, first_epoch);
  end if;
  return new;
end $$;
