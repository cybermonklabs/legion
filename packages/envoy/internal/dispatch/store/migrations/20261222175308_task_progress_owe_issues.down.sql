-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: every earlier build counts a version's tasks in the version's own transaction and never
-- reads task_progress_owed, so nothing it does depends on this trigger. It removes the reads this
-- trigger adds to the commit of every insert into issues. The drop holds ACCESS EXCLUSIVE on issues
-- for its catalog write alone; under the lock timeout below it gives up with 55P03 rather than queue
-- every reader of issues behind a long writer, and the whole script, which runs as one transaction,
-- can simply be run again. It also takes the migration's version off schema_migrations, so the next
-- boot of any build that carries the migration applies it again through the migration runner, with
-- the runner's own lock timeout and retries. The rollbacks of the task-progress triggers run
-- 20261222175308, then 20261222175307, then 20261222175306's, which drops the function both
-- triggers run.
begin;
set local lock_timeout = '2s';
drop trigger if exists task_progress_owe_issues on issues;
delete from schema_migrations where version = 20261222175308;
commit;
