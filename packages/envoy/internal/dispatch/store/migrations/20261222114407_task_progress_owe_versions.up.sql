-- 20261222114407_task_progress_owe_versions.up.sql
--
-- A version's insert owes its issue its task count at the commit of the transaction that wrote it
-- (task_progress_owe, 20261222114406), where that transaction left the issue's count behind the
-- version: deferred to the commit because every writer of this release inserts the version first
-- and records its count after it, in the same transaction (docs.RecordTaskProgress).
--
-- Its own migration, so the transaction holds artifact_versions' SHARE ROW EXCLUSIVE alone, for
-- the catalog write. That lock waits for every transaction that has inserted a version, so each one
-- that did so before the trigger stood has committed before the seed (20261222114409) reads the
-- drift. Every version write that comes while the migration waits for the lock queues behind it, so
-- the migration waits half a second at most, as 20261222114401 does on the queue's writes, and the
-- runner applies it again after a lock timeout while its retry budget holds
-- (pgmigrate.LockTimeoutRetryBudget).
set local lock_timeout = '500ms';

create constraint trigger task_progress_owe_versions after insert on artifact_versions
  deferrable initially deferred
  for each row
  execute function task_progress_owe();
