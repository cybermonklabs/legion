-- The rollback an operator runs by hand, once no process of a build that carries this migration
-- serves, after 20261222114408's: every earlier build counts a version's tasks in the version's own
-- transaction and never reads task_progress_owed, so nothing it does depends on this trigger. It
-- removes the reads this trigger adds to the commit of every insert into artifact_versions. The drop
-- holds ACCESS EXCLUSIVE on artifact_versions for its catalog write alone; under the lock timeout
-- below it gives up with 55P03 rather than queue every version write behind a long one, and the
-- whole script, which runs as one transaction, can simply be run again. It also takes the
-- migration's version off schema_migrations, so the next boot of any build that carries the
-- migration applies it again through the migration runner, with the runner's own lock timeout and
-- retries.
begin;
set local lock_timeout = '2s';
drop trigger if exists task_progress_owe_versions on artifact_versions;
delete from schema_migrations where version = 20261222114407;
commit;
