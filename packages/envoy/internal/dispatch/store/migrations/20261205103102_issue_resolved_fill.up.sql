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
--   2. Pre-deploy census exemption: keeping the `insert` of this singleton row out of the two
--      trigger migrations leaves them made purely of catalog-only statements, so the census exempts
--      their locks on `issues` and `issue_components` from `pgmigrate.CensusTableLimit`. This
--      migration touches only the new table `issue_resolved_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; the listing keeps the walk for the
-- values these rows hold until `done` reads true.
create table issue_resolved_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into issue_resolved_fill (migration_xid) values (pg_current_xact_id());
