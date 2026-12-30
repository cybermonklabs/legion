-- Deletes every saved task text. Run it only when no process serves a build that has the route
-- POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text.
drop table workflow_launch_task_texts;
