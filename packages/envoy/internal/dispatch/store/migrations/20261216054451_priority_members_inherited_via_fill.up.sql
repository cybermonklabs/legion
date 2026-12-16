-- 20261216054451_priority_members_inherited_via_fill.up.sql — the single progress row for the
-- batched boot fill of the projects 20261216054449 stores on `priority_members`
-- (store.FillPriorityMembersInheritedVia).
--
-- 20261216054449 made `priority_members_recompute` write `inherited_via` with each row, and
-- 20261216054450 recomputes the rows below an issue moved to another project. A row written before
-- them holds the column null; the fill recomputes every issue's own rows once, in batches of
-- store.PriorityMembersBatch issues, through the table's one writer, so each takes its projects.
-- Until this row reads done no read takes the column: a held read climbs or walks the issues as it
-- did before (api/issue_queries.go, priorityMembersInheritedViaFilled), so a row the fill has not
-- reached changes no answer.
--
-- Why this progress table is its own migration after 20261216054449 and 20261216054450, as
-- 20261206095644 is after 20261206095642 and 20261206095643: `migration_xid` records
-- `pg_current_xact_id()` of this migration, which runs in a transaction strictly after both
-- committed, so a recompute that ran the function before 20261216054449, and a move of an issue to
-- another project that fired no recompute, took its transaction id before then. The fill waits
-- until `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before its first batch, so every
-- such transaction has ended and its rows are visible to the fill. This migration touches only the
-- new table `priority_members_inherited_via_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill recomputed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits.
create table priority_members_inherited_via_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_inherited_via_fill (migration_xid) values (pg_current_xact_id());
