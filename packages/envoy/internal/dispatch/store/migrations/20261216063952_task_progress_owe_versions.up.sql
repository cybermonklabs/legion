-- 20261216063952_task_progress_owe_versions.up.sql
--
-- A version's insert owes its issue its task count at the commit of the transaction that wrote it
-- (task_progress_owe, 20261216063951), where that transaction left the issue's count behind the
-- version: deferred to the commit because every writer of this release inserts the version first
-- and records its count after it, in the same transaction (docs.RecordTaskProgress).
--
-- Its own migration, so the transaction holds artifact_versions' SHARE ROW EXCLUSIVE alone, for
-- the catalog write, which version writes queue behind for that moment, under the runner's lock
-- timeout. That lock waits for every transaction that has inserted a version, so each one that did
-- so before the trigger stood has committed before the seed (20261216063954) reads the drift.
create constraint trigger task_progress_owe_versions after insert on artifact_versions
  deferrable initially deferred
  for each row
  execute function task_progress_owe();
