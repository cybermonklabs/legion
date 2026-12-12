-- 20261203094524_issue_last_event.up.sql — the id of each issue's newest event, in a table of its
-- own, with the two indexes that hold it in the orders the /api/v2 issue lists read it.
--
-- INFRA-7548 designed the table; INFRA-8202 builds it for the last-update orders of
-- GET /api/v2/issues. A row holds an issue's key, its project's key (an issue's project never
-- changes) and the largest events.id of its events; an issue with no event has no row. It holds
-- no status and no priority: the copies the list's grouped orders sort by are on issue_resolved
-- (20261210120000), whose writer of last_event_id is a deferred trigger on this table
-- (20261210120002).
-- The row goes with its issue (on delete cascade), as the rows of the other tables keyed on
-- issues(key) do, and no code changes an issue's key.
--
-- The id is kept apart from issues so that every write of issues stays what it was before it:
-- the append's update of an issue (events.Broker.QueueAppendWithLogins) changes no column an
-- index of issues covers, so it stays a heap-only (HOT) update, and the index writes each append
-- owes fall on this table's indexes.
--
-- The append, the triggers on events and the boot fill write key, project_key and last_event_id,
-- the table's only columns.
--
-- issue_last_event_last_event_id holds (last_event_id, key in byte order), the order of a list
-- across every project newest first (sort=-updated, read backwards). Each issue's id is the id of
-- one of its own events, so no two rows share one and the key only orders a position a client
-- wrote. issue_last_event_project_last_event_id holds (project_key in byte order, last_event_id
-- newest first, key in byte order newest first): the order of a list grouped by project
-- (group=project sort=-updated), whose groups are ascending in byte order whatever the sort's
-- direction, and of a list of one project. Both hold the key in byte order, as the list's orders
-- break their ties (api's issueKeyByteOrder) and as issues_created_order holds it. The table is
-- new and holds no row, so each index is a plain create index in the migration's transaction,
-- which reads no row.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issues for the migration's short transaction, so a
-- write of an issue waits for it, under the runner's lock_timeout (pgmigrate.LockTimeout, 5 s).
-- 20261203094525_events_issue_last_event creates the statement triggers on events that keep the
-- table for every writer of an event, events.Broker.QueueAppendWithLogins writes it in the
-- statement that appends the event, and store.FillIssueLastEventIDs writes the row of each issue
-- whose events were stored before those triggers, in committed batches after the migrations and
-- before the server listens (cmd/dispatch's openDatabase): a process that cannot fill it exits,
-- so every process of this build that serves reads a full table.
--
-- An earlier release serving beside this build neither reads nor writes the table, and
-- 20261203094525's insert trigger keeps it for the events that release appends.
create table issue_last_event (
  key text primary key references issues(key) on delete cascade,
  project_key text not null,
  last_event_id bigint not null
);

create index issue_last_event_last_event_id on issue_last_event (last_event_id, key collate "C");

create index issue_last_event_project_last_event_id
  on issue_last_event (project_key collate "C", last_event_id desc, key collate "C" desc);
