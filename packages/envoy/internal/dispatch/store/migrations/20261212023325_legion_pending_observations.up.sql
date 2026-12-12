-- 20261212023325_legion_pending_observations.up.sql — the snapshot of a Legion daemon whose record
-- waits for the state events the stream still holds before it.
--
-- Some whole reads of a Legion daemon are made where no sequence gap stands: the read of a project
-- whose typed address a boot or a take-over reads, so that the daemon's snapshot answer retires
-- the address, and the read of a boot whose schema version moved, so that values a migration of the
-- daemon's store rewrote outside any event are recorded. The snapshot such a read takes can be at a
-- sequence past the project's cursor (legion_event_cursors.last_seq), while the stream still holds
-- the events between the two. A snapshot carries each field at its current value alone, so
-- recording it, and moving the cursor to its sequence, would keep only the last value of each
-- field those events moved. The intake (internal/dispatch/legion, recordWhole and cursor.keeps)
-- leaves the cursor where it stands instead, records the read's legion_reads row, and keeps the
-- snapshot's observations here until the events reach the snapshot's sequence: the batch that
-- moves the cursor from below it to it or past it (legion's applyBatch) records them in its own
-- transaction, after the events at or below that sequence and before any above it, and deletes the
-- row. legion_observations then holds each event as its own change and, after them, only what the
-- events did not carry, since a whole read's record writes only the values that moved.
--
-- - project is the project, one row at the most; the row goes with the project.
-- - state_id is the store the snapshot was taken in, the cursor's store as the read found it, and
--   seq the snapshot's state sequence, above the cursor's when the row was written.
-- - read_at is the read's time, which the observations are recorded at, or 1 µs after the
--   project's newest observation where that is later, as every whole read's are.
-- - observations is the snapshot's observations as a JSON array of objects, each with issue_key,
--   field and value, the value as legion_observations holds it.
--
-- A row is deleted unrecorded where the read it holds is no longer the newest word on the store: a
-- later good whole read is recorded, which writes a row of its own here or none; the cursor is
-- reset (a write or a delete of the project's setting); or the batch that reaches the row's
-- sequence finds the cursor at it or past it already, or in another store, as a process of the
-- release before this one leaves it after a rollback, since that release never names this table.
-- Stale values are never recorded.
--
-- Expand only (cmd/dispatch/README.md, "Database migrations"): a new table no earlier release
-- names, whose foreign key holds projects in SHARE ROW EXCLUSIVE until the migration commits.
-- Nothing existing is refused or rewritten.
create table legion_pending_observations (
  project text primary key references projects(key) on delete cascade,
  state_id text not null,
  seq bigint not null,
  read_at timestamptz not null,
  observations jsonb not null
);
