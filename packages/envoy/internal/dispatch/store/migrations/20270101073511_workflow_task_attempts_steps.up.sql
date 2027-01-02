-- The issue lists count and pick an issue's attempts by these seven columns. With all of them in one index, they need no
-- row of a page that is vacuumed. A row is large, because its task column holds the whole text of the task.
--
-- The build holds back each write to the table, for a moment: production had no row and 24,576 bytes there on
-- 1 January 2027. A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index workflow_task_attempts_steps
    on public.workflow_task_attempts (issue_key, task_id, started_at, id) include (task_key, plan_id, team_project);
