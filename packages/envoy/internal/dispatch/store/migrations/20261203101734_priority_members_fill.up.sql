-- 20261203101734_priority_members_fill.up.sql — the single progress row for the batched boot fill
-- replaces: 20261203101734_priority_members_fill.up.sql sha256:17d7b538712cc2abaa18dea39eefdd307cd689417a8a481f6f71c141a21ba975
-- of `priority_members` (store.FillPriorityMembers).
--
-- Migration 20261203101732 created `priority_members` and its deferred constraint triggers on
-- `issues`, and 20261203101733 its trigger on `priority_tuples`, filling nothing. Every write that
-- started after both committed fires those triggers; rows written before them, and writes from
-- transactions that started before them, are filled once by `store.FillPriorityMembers`.
--
-- Why this progress table is its own migration after 20261203101732 and 20261203101733:
--   1. Transaction ordering: `migration_xid` records `pg_current_xact_id()` of this migration,
--      which runs in a transaction strictly after both committed. Every write that could have
--      missed a trigger took its transaction id before that trigger's migration committed and
--      therefore strictly before `migration_xid`. Waiting until
--      `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before filling guarantees every
--      such transaction has ended before the first fill batch reads any row. In the trigger's own
--      migration, a concurrent writer could acquire an xid after the migration's own xid and before
--      its commit, miss the trigger, and not be waited for.
--   2. Pre-deploy census exemption: keeping the `insert` of this singleton row out of the two
--      trigger migrations leaves them made purely of catalog-only statements (`set`,
--      `create table`, `create index`, `create function`, `create trigger`), so the census exempts
--      their locks on `issues` and `priority_tuples` from `pgmigrate.CensusTableLimit`. This
--      migration touches only the new table `priority_members_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; reads keep the recursive walk until
-- `done` reads true.
--
-- `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and
-- `20261203101734_priority_members_fill` store the `advances` walk from each asserted relation down
-- `issues.parent_key`, so `GET /api/v1/priorities` need not walk it on every request. Each of the
-- three censuses answers `0`.
--
-- The trigger migrations each take `SHARE ROW EXCLUSIVE` on their own table with their own 500 ms
-- `lock_timeout`, no `ACCESS EXCLUSIVE` lock on any existing table. They are separate because
-- priorities lock `priority_tuples` then `issues`, while issue writes lock them in the reverse
-- order: combining the two could leave a migration waiting for a writer that waits for it. See
-- `TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` and
-- `TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables` in
-- `internal/dispatch/store`.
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
create table priority_members_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fill (migration_xid) values (pg_current_xact_id());
