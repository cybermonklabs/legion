-- 20261216063949_task_progress_owed.up.sql
--
-- One row per issue whose stored task count (issues.tasks_done, tasks_total and tasks_version)
-- may not be this build's count of its primary document's latest version: the issue's key and
-- when it was owed. The task progress loop of every process (docs.Service.
-- RunTaskProgressReconciliation) takes the rows oldest first, counts each issue whose count is
-- still drift (docs.TaskProgressDrift), and deletes an issue's row under the issue's owner lock in
-- the transaction that writes its count, or once it finds the count current; a row it could not
-- take stays. Its writers: the deferred triggers that owe an issue at the commit of a version or
-- of an issue whose count does not name the latest version (task_progress_owe, 20261216063951 to
-- 20261216063953), the migration that owes the drift standing before them (20261216063954), and the
-- loop's own step that owes each issue a stamp of another rule vouches for. The loop reads the rows
-- in owed_at order through the index below.
--
-- A row goes with its issue (on delete cascade). The rows are data like the counts they describe,
-- so a restore restores them with those counts and stamps, and leaves owed what was owed and
-- settled what was settled. The release before reads and writes none of it and boots and writes
-- over the schema this leaves, so an image rollback needs no down migration. Creating the foreign
-- key takes issues' SHARE ROW EXCLUSIVE for the catalog write, which issue writes queue behind for
-- that moment, under the runner's lock timeout; the migration reads, refuses and rewrites no row.
create table task_progress_owed (
  issue_key text primary key references issues (key) on delete cascade,
  owed_at timestamptz not null default now()
);
create index task_progress_owed_owed_at on task_progress_owed (owed_at, issue_key);
