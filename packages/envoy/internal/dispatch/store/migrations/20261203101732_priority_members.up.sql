-- replaces: 20261203101732_priority_members.up.sql sha256:82d269c1695ce4f5b990b10c435be8a446c70bfe83ce0f4f2478126722237273
-- replaces: 20261203101732_priority_members.up.sql sha256:90ba7fa92bbdc0d8022340fe24932cc63ca116f62ad6a077b93b7c02383eeb11
--
-- 20261203101732_priority_members.up.sql — the stored projection of `advances` priority
-- membership, the function that writes it, and the deferred constraint triggers on
-- `issues.parent_key` that keep it equal to that source. The trigger on its other source,
-- `priority_tuples`, is migration 20261203101733's.
--
-- `priority_members` stores the materialized result of the `advances` walk, the descent of the
-- issue parent tree from every asserted `advances` tuple, so a read takes each priority's member
-- issues from it in place of walking that tree on every request (api/priority_queries.go, once the
-- fill below has recorded itself done). One row per (priority_id, issue_key) where the issue exists
-- in `issues` and either states the priority itself (`own`) or inherits it from an ancestor 1..32
-- links above it along `issues.parent_key` (`inherited`). A row exists if and only if
-- `own or inherited`.
--
-- Live and gone priorities are both kept here: reads narrow to the live priorities' ids
-- (`prioritystore.List`), so restoring a priority needs no recompute and deleting one touches no
-- row here. No foreign key is declared to `issues` or `priority_nodes`: a `references` clause
-- would make the pre-deploy census size those tables and would lock them on every projection
-- write.
--
-- `priority_members_recompute` is the table's one writer, for the triggers and for the boot fill
-- (store.FillPriorityMembers); no Go code writes a row and no script reconciles it. The triggers
-- that call it:
--   - `issues` (here): after insert with a non-null `parent_key`, and after update of `parent_key`
--     when `old.parent_key is distinct from new.parent_key`, recompute every priority for the moved
--     issue's subtree. An event append's update of `issues` does not name `parent_key`, so the
--     membership insert/parent triggers do not fire; the later issues_priority_members_pair trigger still follows event appends.
--   - `priority_tuples` (20261203101733): after insert of an `advances` fact
--     (`from_kind = 'issue'`, `kind = 'advances'`, `to_kind = 'priority'`), recompute that
--     priority for the stating issue's subtree.
--
-- Concurrency: two transactions can each change a source the other's recompute reads (a reparent
-- of Y under X beside an assert on an ancestor of X). The triggers therefore run as deferred
-- constraint triggers (`deferrable initially deferred`), and every recompute takes one
-- transaction-scoped advisory lock (`priority_members_lock`, which the fill's batches take too)
-- before any read. Deferred, they run at commit after the writer's statements and hold no lock
-- that a waiting writer waits on, so they add no deadlock; under the advisory lock each recompute
-- sees every transaction committed before it. `priority_members_recompute` refuses to run outside
-- READ COMMITTED because under REPEATABLE READ or SERIALIZABLE its reads would not see a commit
-- made while it waited for the advisory lock.
--
-- The depth bound is 32 (`refs.IssueDepthCap` / `parentDepthCapSQL`), matching every recursive
-- issue walk in the server, so a cycle committed by a raced reparent still terminates with the
-- exact same membership as the walk.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create table`, `create index`,
-- `create function` or `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for writers only, never
-- for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration
-- locks no other existing table. It holds the lock of `issues` alone because a priority write
-- locks `priority_tuples` then `issues` and an issue write `issues` then `priority_tuples`: a
-- migration that held one of the two while it waited for the other would wait on a writer that
-- waits on it. No statement takes ACCESS EXCLUSIVE on `issues`, `asks`, `graph_nodes`,
-- `graph_tuples` or `artifacts`.
--
-- The fill's progress table and row live in migration 20261203101734, after both triggers, both so
-- these migrations stay catalog-only and so the progress row's `pg_current_xact_id()` is strictly
-- after the transactions that committed the triggers.
--
-- `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and
-- `20261203101734_priority_members_fill` store the `advances` walk for `GET /api/v1/priorities`.
-- This migration creates `priority_members_issue` on `issue_key`. Each of the three censuses
-- answers `0`.
--
-- `TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` in `internal/dispatch/store`
-- checks the two writer lock orders.
-- `TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables` checks the migration locks:
-- both trigger migrations are catalog-only and exempt from the table-size limit, and the
-- fill-progress migration locks only its own table.
--
-- `store.FillPriorityMembers` recomputes membership for issues and relations older than the
-- triggers. Every process starts it in the background at boot (`api.RunPriorityMembersFill`)
-- without a lease. Before the first batch it waits for `pg_snapshot_xmin(pg_current_snapshot())` to
-- pass `migration_xid`, so writes from before the triggers existed are visible. The wait is on
-- transaction IDs cluster-wide, so an older write transaction in a different database on the same
-- Postgres server can delay the fill until it ends.
--
-- Each batch starts a short transaction on the shared pool, takes `priority_members_lock` and locks
-- the progress row `for update`. It recomputes up to `store.PriorityMembersBatch` (500) issues
-- above the cursor in key order, moves the cursor and commits. A batch finding no issue left sets
-- `done`, so processes share the batches and stop when they see `done`.
--
-- The logs are `dispatch: the priority_members fill began` with cursor and batch size, `dispatch:
-- the priority_members fill is filling` every 30 s while it runs, and `dispatch: the
-- priority_members fill finished` with issue count, batch count and duration. A pass waiting for
-- older transactions logs `dispatch: the priority_members fill is waiting for transactions older
-- than the migration` once. A pass finding `done` logs `dispatch: the priority_members fill has
-- nothing to do: every issue stored before this release has its membership` and reads nothing else.
--
-- A failed pass logs at ERROR and retries after a jittered wait of about 30 s; if the progress row
-- is missing, that process stops retrying.
--
-- Once `done` is true, the full and summary reads of `GET /api/v1/priorities` and `GET
-- /api/v2/priorities` take their members from `priority_members` (`priorityReadQuery`,
-- `prioritySummaryQuery` in `internal/dispatch/api/priority_queries.go`). Until then and at a cut
-- (`as_of`) for reads that support it, they use the walking statements.
-- `TestThePrioritiesReadAnswersAsTheMergeBaseAnswers` in `internal/dispatch/api` compares both
-- paths byte for byte. Each process reads the record on its first live priority read, at most once
-- a second thereafter while not done, and caches a done result for its life.
--
-- `graphcensus.CensusPriorityMembers` compares the table with the read's own
-- `prioritystore.AdvancesMemberWalk` in one read-only repeatable-read transaction. Its summary is
-- one line: `census: priority_members table=N walk=N table_md5=… walk_md5=… only_in_table=N
-- only_in_walk=N`. It prints up to 20 rows of each kind of difference, then `census:
-- priority_members ok` or `census: priority_members REFUSED (N difference(s))`. Tests run it; the
-- `census` subcommand does not.
--
-- A rollback to the preceding release leaves the table, functions, triggers and progress row in
-- place. That release neither reads nor fills the table, but its writes fire the triggers to keep
-- the rows current. When the newer release restarts, an interrupted fill resumes at its cursor.
--
-- Migrations `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and
-- `20261203101734_priority_members_fill` store the `advances` membership that `GET
-- /api/v1/priorities` otherwise walks on every request, the walk from each asserted `advances`
-- relation down `issues.parent_key`.
-- `priority_members` holds one row for each priority and each issue its walk reaches: `own` where
-- the issue's own newest `advances` tuple for that priority asserts it, `inherited` where an issue
-- 1 to 32 links above it along `parent_key` does, and a row exists exactly when one of the two
-- holds.
-- It keeps the pairs of a priority that has gone, which the reads leave out as they leave out its
-- relations, and it declares no foreign key, so the census sizes no other table for it.
-- `20261203101732` creates the table, its index on `issue_key`, the functions
-- `priority_members_lock` and `priority_members_recompute`, and two deferred constraint triggers
-- on `issues`: after an insert with a parent, and after an update that changes `parent_key`.
-- `20261203101733` creates the deferred constraint trigger on `priority_tuples`, after an insert
-- of an `advances` fact.
-- `priority_members_recompute` is the table's one writer: each trigger calls it at the commit of
-- the write that fired it, for the subtree of the issue the write names, and the boot fill
-- calls it for each batch of issues; no Go code writes a row and no script reconciles the table.
-- It takes `priority_members_lock`, one advisory transaction lock, before it reads a source row,
-- so two writes that each change what the other's recompute reads are recomputed one after the
-- other, and it refuses to run under REPEATABLE READ or SERIALIZABLE, whose snapshot would not see
-- a write committed while it waited for that lock.
-- An event append's update of `issues` sets no `parent_key`, so it fires neither trigger; it fires
-- `issues_priority_members_pair` (20261206010101).
-- Each trigger migration takes `SHARE ROW EXCLUSIVE` on its one table, which waits for that
-- table's writers and for no reader, under a 500 ms `lock_timeout`, and no `ACCESS EXCLUSIVE` lock
-- on any existing table.
-- The two tables' triggers are two migrations because a priority write locks `priority_tuples` and
-- then `issues`, and an issue write `issues` and then `priority_tuples`: one migration that held
-- the lock of one table while it waited for the other would wait for a write that waits for it,
-- until its `lock_timeout` ended the attempt
-- (`TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` in
-- `internal/dispatch/store`).
-- `20261203101734` creates `priority_members_fill`, the fill's one progress row: its cursor,
-- `done`, and `migration_xid`, the migration's own transaction id, later than the commits of both
-- trigger migrations.
-- Every statement of the two trigger migrations is catalog-only, so the census exempts them from
-- its table-size limit, and `20261203101734` locks only the table it creates
-- (`TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables`).
-- Each census answers `0`.

set local lock_timeout = '500ms';

create table priority_members (
  priority_id text not null,
  issue_key text not null,
  own boolean not null,
  inherited boolean not null,
  primary key (priority_id, issue_key),
  check (own or inherited)
);

create index priority_members_issue on priority_members (issue_key);

-- priority_members_lock takes the one transaction-scoped advisory lock every writer of
-- `priority_members` takes before it reads a source row: each recompute below, and each batch of
-- the boot fill (store.FillPriorityMembers) before it reads its cursor. The key is spelled here
-- alone, so the two cannot come to take different locks.
create or replace function priority_members_lock() returns void language plpgsql as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);
end $$;

-- priority_members_recompute refreshes `priority_members` for `p_root_keys` (and, when
-- `p_include_descendants` is true, their descendants up to 32 links down `issues.parent_key`),
-- narrowed to `p_priority_id` when non-null or across all priorities when null.
--
-- It must run under READ COMMITTED and takes the single advisory transaction lock before reading
-- any source row. Both the deferred triggers and the batched boot fill call this function so one
-- SQL definition defines membership everywhere.
create or replace function priority_members_recompute(
  p_root_keys text[],
  p_priority_id text default null,
  p_include_descendants boolean default true
) returns void language plpgsql as $$
declare
  v_isolation text;
  v_targets text[];
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'priority_members_recompute requires READ COMMITTED isolation (got %): under a fixed snapshot its reads would miss a concurrent write committed while waiting on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- Serialize all writers of priority_members (triggers and fill batches) before any read so each
  -- recompute reads a state strictly after every writer that held this lock before it.
  perform public.priority_members_lock();

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  if p_include_descendants then
    with recursive subtree_walk (key, depth, path, is_cycle) as (
      select i.key, 0, array[i.key], false
      from public.issues i
      where i.key = any(p_root_keys)
      union all
      select c.key, s.depth + 1, s.path || c.key, c.key = any(s.path)
      from subtree_walk s
      join public.issues c on c.parent_key = s.key
      where not s.is_cycle and s.depth < 32
    )
    select array_agg(distinct key) into v_targets from subtree_walk;
  else
    select array_agg(i.key) into v_targets
    from public.issues i
    where i.key = any(p_root_keys);
  end if;

  if v_targets is null or cardinality(v_targets) = 0 then
    return;
  end if;

  if p_priority_id is not null then
    delete from public.priority_members
    where priority_id = p_priority_id
      and issue_key = any(v_targets);
  else
    delete from public.priority_members
    where issue_key = any(v_targets);
  end if;

  -- Climb at most 32 links along issues.parent_key from every target issue. Because each issue has
  -- at most one parent_key, every target produces at most 33 rows even in the presence of a cycle,
  -- and matches the walk's 32-link depth bound (depth 0 = own, depth 1..32 = inherited).
  with recursive above (issue_key, ancestor_key, depth) as (
    select t.key, t.key, 0
    from unnest(v_targets) as t(key)
    union all
    select a.issue_key, i.parent_key, a.depth + 1
    from above a
    join public.issues i on i.key = a.ancestor_key
    where i.parent_key is not null and a.depth < 32
  ),
  ancestors as materialized (
    select distinct ancestor_key from above
  ),
  seeds as materialized (
    select newest.from_id as issue_key, newest.to_id as priority_id
    from (
      select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
      from public.priority_tuples t
      where t.from_kind = 'issue'
        and t.kind = 'advances'
        and t.to_kind = 'priority'
        and t.from_id in (select ancestor_key from ancestors)
        and (p_priority_id is null or t.to_id = p_priority_id)
      order by t.from_id, t.to_id, t.seq desc
    ) newest
    where newest.asserted
  )
  insert into public.priority_members (priority_id, issue_key, own, inherited)
  select s.priority_id,
         a.issue_key,
         bool_or(a.depth = 0) as own,
         bool_or(a.depth > 0) as inherited
  from above a
  join seeds s on s.issue_key = a.ancestor_key
  group by s.priority_id, a.issue_key;
end $$;

create or replace function issues_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.key], null, true);
  return null;
end $$;

create constraint trigger issues_priority_members_insert
  after insert on issues
  deferrable initially deferred
  for each row
  when (new.parent_key is not null)
  execute function issues_priority_members_recompute();

create constraint trigger issues_priority_members_parent
  after update of parent_key on issues
  deferrable initially deferred
  for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function issues_priority_members_recompute();
