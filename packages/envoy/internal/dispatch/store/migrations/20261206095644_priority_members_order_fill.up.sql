-- replaces: 20261206095644_priority_members_order_fill.up.sql sha256:b5cfed45ceccc88352df0805d9ed559825a514e23f7209f52ef9edb4bac93752
-- replaces: 20261206095644_priority_members_order_fill.up.sql sha256:48915d2e27de1670249c807318b6ee9b88760e440aa26310c538987819c1fb9d
-- 20261206095644_priority_members_order_fill.up.sql — the single progress row for the batched
-- boot fill of the rank and the creation time 20261206095642 stores on `priority_members`
-- (store.FillPriorityMembersOrder).
--
-- 20261206095642 made `priority_members_recompute` write the two with each row, and 20261206095643
-- writes an issue's rank onto its rows when it changes. A row written before them holds both null,
-- or its rank as it was at its write; the fill updates every issue's rows once, in place, where
-- they hold other values than the issue's, so each takes its issue's two. It is a progress row of
-- its own, beside `priority_members_fields_fill`'s, so a deployment whose fields are filled keeps
-- its listing while this fill runs: a priority's page reads the stored order only once this row
-- reads done, and sends the listing's own text until then (api/priority_page.go,
-- priorityPageSource).
--
-- Why this progress table is its own migration after 20261206095642 and 20261206095643, as
-- 20261206010102 is after 20261206010100 and 20261206010101: `migration_xid` records
-- `pg_current_xact_id()` of this migration, which runs in a transaction strictly after both
-- committed, so a recompute that ran 20261206010100's function, and a write of a rank that fired no
-- trigger, took its transaction id before then. The fill waits until
-- `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before its first batch, so every such
-- transaction has ended and its rows are visible to the fill.
-- This migration touches only the new table `priority_members_order_fill` and locks no existing
-- table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits.
--
-- api.RunPriorityMembersOrderFill runs store.FillPriorityMembersOrder from boot in the
-- background with no lease, as the fields fill does. Its log distinguishes `dispatch: the
-- priority_members order fill began`, `… is filling`, `… finished`, `… is waiting for transactions
-- older than the migration` and `… has nothing to do: every row stored before this release has its
-- issue's rank and creation time`.
create table priority_members_order_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_order_fill (migration_xid) values (pg_current_xact_id());
