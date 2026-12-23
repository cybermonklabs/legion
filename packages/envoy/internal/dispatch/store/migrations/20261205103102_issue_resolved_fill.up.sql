-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:1868e1937004a4dbed5401f02956b7ba5b0096fd0fddf111c8d9369f48742302
-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:90ca1f6e48cdbda6997ddf75f1f4e4087cebc7df4ce73706dd422a8de7fb1253
-- replaces: 20261205103102_issue_resolved_fill.up.sql sha256:3109e285a6ba68c4d3b815ea3e8ab1865fa1ce571c3d1233738ddacbd9b3912d
-- 20261205103102_issue_resolved_fill.up.sql — the single progress row for the batched boot fill
-- of `issue_resolved` (store.FillIssueResolved).
--
-- Migration 20261205103100 created `issue_resolved` and its deferred constraint triggers on
-- `issues`, and 20261205103101 its triggers on `issue_components`, filling nothing. Every write that
-- started after both committed fires those triggers; issues written before them, and writes from
-- transactions that started before them, are filled once by `store.FillIssueResolved`.
--
-- Why this progress table is its own migration after 20261205103100 and 20261205103101, as
-- 20261203101734 is after the triggers of priority_members:
--   1. Transaction ordering: `migration_xid` records `pg_current_xact_id()` of this migration,
--      which runs in a transaction strictly after both committed. Every write that could have
--      missed a trigger took its transaction id before that trigger's migration committed and
--      therefore strictly before `migration_xid`. Waiting until
--      `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before filling guarantees every
--      such transaction has ended before the first fill batch reads any row.
--   2. Catalog-only trigger migrations: the progress row is the one row these three migrations
--      write, so it lives here, and 20261205103100 and 20261205103101 write the catalog alone.
-- This migration touches only the new table `issue_resolved_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; the listing keeps the walk for the
-- values these rows hold until `done` reads true.
--
-- Projection, trigger locks, reader cutover, census comparison and rollback:
-- 20261205103100_issue_resolved.up.sql.
--
-- The fill, `store.FillIssueResolved`, writes the row of every issue stored before the triggers
-- existed; every process runs it in the background from boot (`api.RunIssueResolvedFill`), with no
-- lease, as the fill of `priority_members` runs: it waits for every write transaction older than
-- `migration_xid`, and each batch is one short transaction that takes `priority_members_lock`,
-- then the progress row `for update`, recomputes the next 500 issues above the cursor
-- (`store.IssueResolvedBatch`), moves the cursor and commits.
-- store.IssueResolvedFill (CursorFill.Run) owns the fill's start, progress, completion, waiting
-- and nothing-owed log lines; api.RunIssueResolvedFill logs a failed pass, a failed read of
-- whether the fill is done, and a progress row that is gone.
-- A failed pass is logged at ERROR and runs again about 30 s later; a progress row that is gone
-- stops it for good.

create table issue_resolved_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into issue_resolved_fill (migration_xid) values (pg_current_xact_id());
