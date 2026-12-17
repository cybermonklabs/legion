-- 20261216063953_task_progress_owe_issues.up.sql
--
-- An issue's insert owes it its task count at the commit of the transaction that wrote it
-- (task_progress_owe, 20261216063951), where that transaction left the issue with no count of its
-- primary document's latest version: the create route writes the issue, its spec, the spec's
-- version and the count in one transaction, which owes nothing, and an issue a writer inserts with
-- no count is owed.
--
-- Its own migration, so the transaction holds issues' SHARE ROW EXCLUSIVE alone, for the catalog
-- write, which issue writes queue behind for that moment, under the runner's lock timeout. That
-- lock waits for every transaction that has inserted an issue, so each one that did so before the
-- trigger stood has committed before the seed (20261216063954) reads the drift.
create constraint trigger task_progress_owe_issues after insert on issues
  deferrable initially deferred
  for each row
  execute function task_progress_owe();
