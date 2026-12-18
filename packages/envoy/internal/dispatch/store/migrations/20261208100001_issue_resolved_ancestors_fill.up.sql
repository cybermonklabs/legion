-- 20261208100001_issue_resolved_ancestors_fill.up.sql — dedicated progress for the ancestry
-- boot fill (store.FillIssueResolvedAncestors), not a reset of issue_resolved_fill.
--
-- This transaction commits after 20261208100000's recompute replacement. Its migration_xid is
-- therefore strictly later than a transaction that could have used the old function. CursorFill
-- waits for pg_snapshot_xmin(pg_current_snapshot()) > migration_xid before its first batch, so
-- all such writes are visible before it recomputes. Keeping this insert out of the column's
-- migration also leaves that migration catalog-only for the pre-deploy census.
--
-- This migration touches only its new table and locks no existing table. The fill commits one
-- keyset batch at a time, with cursor the last issues.key written, and records done and
-- completed_at only after all keys have been processed. A restart continues after that cursor.
create table issue_resolved_ancestors_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into issue_resolved_ancestors_fill (migration_xid) values (pg_current_xact_id());
