-- replaces: 20261206010102_priority_members_fields_fill.up.sql sha256:8373ebfefdb007e9ac5b2fee092b4bf24cfd2c2a62111056f020e78c8a444248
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
-- transaction has ended and its rows are visible to the fill. Keeping the insert of this row out
-- of the two other migrations also leaves them catalog-only, so the census exempts their locks.
-- This migration touches only the new table `priority_members_fields_fill` and locks no existing
-- table.
--
-- `cursor` is the last `issues.key` the fill wrote in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits.
--
-- Migrations `20261206010100_priority_members_fields`,
-- `20261206010101_priority_members_fields_trigger` and
-- `20261206010102_priority_members_fields_fill` store on each row of `priority_members` the values
-- of its issue that the priorities read counts, narrows and dates by:
-- `project_key`, `status`, `closed_at`, `claimed` (whether `claimed_by` is set), `last_seq`, and
-- the newest-event pair `last_event_at` and `last_event_at_seq`, the same on every row of one
-- issue.
-- `20261206010100` adds the seven as nullable columns, which writes the catalog alone and holds
-- `priority_members` `ACCESS EXCLUSIVE` for that write under a 500 ms `lock_timeout`, and replaces
-- `priority_members_recompute` so every row it writes takes the seven from its issue.
-- `20261206010101` creates three deferred constraint triggers on `issues`, under `SHARE ROW
-- EXCLUSIVE` on `issues` alone:
-- after an update that changes the project, the status, the close or whether the issue is claimed,
-- it writes the four onto that issue's own rows in place;
-- after an update that changes `last_seq` or the pair, which every event append makes whichever
-- build appends, it writes the three onto that issue's rows;
-- and after a delete of an issue, it deletes that issue's rows, since the table declares no
-- foreign key to `issues` (`TestADeletedIssueLeavesNoRowOfPriorityMembers`).
-- None inserts a row: `priority_members_recompute` stays the one writer that inserts rows.
-- Each firing runs at the commit of the write, in the order of the writes, so the last one writes
-- what the transaction leaves.
-- The same migration creates the immediate twins of the four triggers `20261203101732` and
-- `20261205103100` put on `issues`, and replaces `events_session_title` (`20261117100015`) by the
-- same function that first takes `priority_members_lock` as its three triggers take it; `create or
-- replace function` locks no table, so the migration still locks `issues` alone.
-- The lock commentary in 20261206010101_priority_members_fields_trigger.up.sql explains both.
-- `20261206010102` creates `priority_members_fields_fill`, the fill's one progress row, with its
-- own `migration_xid`.
-- The fill, `store.FillPriorityMembersFields`, run from boot in the background by
-- `api.RunPriorityMembersFieldsFill` with no lease, is store.FillPriorityMembers over its own
-- record:
-- it waits past `migration_xid`, then updates every issue's rows in place, in batches of 500 that
-- take the lock exclusive, where they hold other values than the issue's, which writes the seven
-- onto the rows stored before.
-- Its last batch, in the transaction that records it done, deletes every row whose issue is gone:
-- a row of an issue deleted before `20261206010101` created the delete trigger holds its values
-- null, and the read over the stored values, which reads the table with no join to `issues`, would
-- count it under no status (`TestTheFieldsFillDeletesTheRowsOfAnIssueGoneBeforeItsTriggers`,
-- `TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill`).
-- It logs `dispatch: the priority_members fields fill began`, `… is filling`, `… finished`, `… is
-- waiting for transactions older than the migration` and `… has nothing to do: every row stored
-- before this release has its issue's fields`.
-- Once both fills' records read `done`, the full read and the summary take the seven from the
-- table (`priorityReadQuery`, `prioritySummaryQuery`), probing `events_issue_key_seq_key` for an
-- issue whose stored pair does not name its event of `last_seq`, as the read over `issues` does;
-- until the fields' fill is done they send the read over `issues` that this release's predecessor
-- sends (`priorityReadIssuesQuery`, `prioritySummaryIssuesQuery`), and the three paths answer the
-- same bytes (`TestThePrioritiesReadAnswersAsTheMergeBaseAnswers`,
-- `TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns`).
-- `graphcensus.CensusPriorityMembers` compares the seven of each row with its issue's too,
-- printing `census: priority_members fields_differing=N` and each row that differs.
-- Each census answers `0`; a rollback leaves the columns, the functions and the triggers, which
-- keep the rows right whichever build writes.

create table priority_members_fields_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fields_fill (migration_xid) values (pg_current_xact_id());
