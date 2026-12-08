-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:008760f3210a3d83ede58b81ad9a017d3b611aec7bca45d179ffec3a849d3542
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:96bd7950a614170d402333e4675bda8c935ad75379b5ebf56178d227bca552c2
--
-- 20261203101733_priority_members_tuples.up.sql — the deferred constraint trigger on
-- `priority_tuples` that keeps 20261203101732's `priority_members` equal to its `advances` facts.
--
-- After insert of an `advances` fact (`from_kind = 'issue'`, `kind = 'advances'`,
-- `to_kind = 'priority'`), it recomputes that priority for the stating issue's subtree through
-- `priority_members_recompute`, the table's one writer, at the commit of the writer's transaction
-- and under the advisory lock every writer of the table takes (20261203101732 says why it is
-- deferred and locked).
--
-- Locks and pre-deploy census: every statement here is a `set`, `create function` or
-- `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `priority_tuples` (waits for writers
-- only, never for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this
-- migration locks no other existing table. It is a migration of its own, apart from the trigger on
-- `issues`, because a priority write locks `priority_tuples` then `issues` and an issue write
-- `issues` then `priority_tuples`: one transaction that took the lock of both tables would hold
-- one while it waited for the other, behind a writer that waits on it. Between the two migrations
-- a write of `priority_tuples` fires no trigger, so the fill (20261203101734) waits for every
-- transaction older than its progress row, which this migration's commit precedes.
--
-- `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and
-- `20261203101734_priority_members_fill` store the `advances` walk from each asserted relation down
-- `issues.parent_key`, so `GET /api/v1/priorities` need not walk it on every request. Each of the
-- three censuses answers `0`.
--
-- The trigger migrations each take `SHARE ROW EXCLUSIVE` on their own trigger table and no `ACCESS
-- EXCLUSIVE` lock on an existing table. Both are catalog-only and exempt from the table-size limit;
-- the progress migration locks only the table it creates.
-- `TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` in `internal/dispatch/store`
-- and `TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables` check these properties.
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

create or replace function priority_tuples_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
  return null;
end $$;

create constraint trigger priority_tuples_priority_members
  after insert on priority_tuples
  deferrable initially deferred
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_tuples_priority_members_recompute();
