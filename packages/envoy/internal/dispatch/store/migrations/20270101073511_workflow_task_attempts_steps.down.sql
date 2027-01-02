-- Run it once no process serves a build whose issue lists read the attempts through this index: without it they read the
-- rows of the attempts, with the text of each task.
--
-- The version's row goes too, so the next build that holds the up file makes the index again.
set local lock_timeout = '500ms';
drop index public.workflow_task_attempts_steps;
delete from public.schema_migrations where version = 20270101073511;
