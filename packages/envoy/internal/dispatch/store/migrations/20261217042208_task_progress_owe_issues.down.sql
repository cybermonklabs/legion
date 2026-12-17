-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves: every earlier build counts a version's tasks in the version's own transaction and never
-- reads task_progress_owed, so nothing it does depends on this trigger. It removes the reads this
-- trigger adds to the commit of every insert into issues. The drop holds ACCESS EXCLUSIVE on issues
-- for its catalog write alone; under the lock timeout below it gives up with 55P03 rather than queue
-- every reader of issues behind a long writer, and can simply be run again. The rollbacks of the
-- task-progress triggers run 20261217042208, then 20261217042207, then 20261217042206's, which drops
-- the function both triggers run. Each leaves its migration's version row, so no boot creates the
-- trigger again; before a build that carries it serves once more, run its .up.sql statements by hand.
set lock_timeout = '2s';
drop trigger if exists task_progress_owe_issues on issues;
