-- A side question that envoy-dispatch carry-side-questions sent after a way back to an earlier release, and whose
-- send that release's listener kept (202): the listener holds the copy in a keep, which is no delivery. A later send
-- under the same key answers 200 with duplicate true, as a keyed repeat of the kept copy
-- (legion-envoy-v82.0.0 cmd/listener/stored_copy.go:150-157), which is no delivery either.
--   side_question_kept_at  when a carried send of the question was first kept. Null for every other question.
-- No other column can hold this: side_question_unavailable_at is set for a refused send as well, side_question_sent_at
-- starts the wait for the writer's answer, and the copy columns stay set for every question no send has settled.
--
-- Every row stored before this migration holds null, and so does each row the release before this one stores beside
-- it: its insert names its columns, and its updates name none of this one.
--
-- Locks: ACCESS EXCLUSIVE on definitions, for a write of the catalog alone: a nullable column with no default rewrites
-- and reads no row. Each Define inserts a row, and each insert queues behind the lock request while it waits, so the
-- lock_timeout is short. Where it runs out, the attempt rolls back and lets go of its locks, and the runner tries the
-- migration again after a pause, within its budget (pgmigrate.LockTimeoutRetryBudget).
-- Rollback: an image rollback alone; this file's .down.sql drops the column.
set local lock_timeout = '500ms';
alter table definitions
  add column side_question_kept_at timestamptz;
grant select (side_question_kept_at) on definitions to dispatch_reader;
