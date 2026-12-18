-- 20261218185815_agent_tokens_projects_announced.up.sql
--
-- A change of the projects a token is held to (agent_tokens.projects, its credential's list, which
-- decides the projects its viewer sees) notifies dispatch_access_changed at commit through the
-- previous migration's access_change_announced, for the reason that migration gives. The trigger
-- fires only where the list changed, so a token's use, which writes other columns of its row,
-- announces nothing.
--
-- The create takes agent_tokens' SHARE ROW EXCLUSIVE for its catalog write, alone in its
-- transaction. While it waits for that lock behind a writer, a token's use queues behind the
-- create, for at most the runner's lock timeout of each attempt (pgmigrate.LockTimeout, 5 s), after
-- which the attempt gives the lock up and the writes go on. The release before this one reads and
-- writes agent_tokens as it did, and a rollback to it is an image rollback.
create trigger agent_tokens_projects_announced after update of projects on agent_tokens
  for each row when (old.projects is distinct from new.projects)
  execute function access_change_announced();
