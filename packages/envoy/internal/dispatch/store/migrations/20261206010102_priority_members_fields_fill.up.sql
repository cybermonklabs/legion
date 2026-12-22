-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:8373ebfefdb007e9ac5b2fee092b4bf24cfd2c2a62111056f020e78c8a444248
-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:6a3ea6ea503eaa68088dc42fb2964cc9382012defdbddaec15ac7fd39729e569
-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:665310c257da37f7db7105a4560664218cf13eb0fd238fc9ec5e9b43d560977a
-- 20261206010102_priority_members_fields_fill.up.sql — the single progress row for the batched
-- boot fill of the fields 20261206010100 stores on `priority_members`
-- (store.FillPriorityMembersFields).
--
-- 20261206010100 made `priority_members_recompute` write the fields with each row, and
-- 20261206010101 writes an issue's values onto its rows when one of them changes. A row written
-- before them holds its fields null, or as they were at its write; the fill updates every issue's
-- rows once, in place, where they hold other values than the issue's, so each takes its issue's
-- values. It is a progress row of its own, beside `priority_members_fill`'s, so a deployment whose
-- membership is filled keeps reading it while this fill runs: the read takes the fields from
-- `priority_members` only once this row reads done, and from `issues` until then
-- (api/priority_queries.go).
--
-- Why this progress table is its own migration after 20261206010100 and 20261206010101, as
-- 20261203101734 is after the membership's two trigger migrations: `migration_xid` records
-- `pg_current_xact_id()` of this migration, which runs in a transaction strictly after both
-- committed, so a recompute that ran 20261203101732's function, and an update of a field that
-- fired no trigger, took its transaction id before then. The fill waits until
-- `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before its first batch, so every such
-- transaction has ended and its rows are visible to the fill.
-- This migration touches only the new table `priority_members_fields_fill` and locks no existing
-- table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits.
--
-- Projection, reader cutover, census comparison and rollback:
-- 20261206010100_priority_members_fields.up.sql. Lock ordering:
-- 20261206010101_priority_members_fields_trigger.up.sql.
-- The fill, `store.FillPriorityMembersFields`, run from boot in the background by
-- `api.RunPriorityMembersFieldsFill` with no lease, runs the same batched pass as
-- store.FillPriorityMembers (`store.CursorFill.Run`), with its own progress row and its own
-- statement: it waits past `migration_xid`, then updates every issue's rows in place, in batches
-- of `store.PriorityMembersBatch` issues that take the lock exclusive, where they hold other
-- values than the issue's, which writes the seven onto the rows stored before.
-- Its last batch, in the transaction that records it done, deletes every row whose issue is gone:
-- a row of an issue deleted before `20261206010101` created the delete trigger holds its values
-- null, and the read over the stored values, which reads the table with no join to `issues`, would
-- count it under no status (`TestTheFieldsFillDeletesTheRowsOfAnIssueGoneBeforeItsTriggers`,
-- `TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill`).
-- It logs `dispatch: the priority_members fields fill began`, `… is filling`, `… finished`, `… is
-- waiting for transactions older than the migration` and `… has nothing to do: every row stored
-- before this release has its issue's fields`.

create table priority_members_fields_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fields_fill (migration_xid) values (pg_current_xact_id());
