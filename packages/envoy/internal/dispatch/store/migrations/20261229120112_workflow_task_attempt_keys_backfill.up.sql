-- Keep source identities live through the fill. A concurrent writer's trigger wins on conflict.
insert into public.workflow_task_attempt_keys (issue_key, id, task_id, task_key, started_at, plan_id, team_project)
select a.issue_key, a.id, a.task_id, a.task_key, a.started_at, a.plan_id, a.team_project
from public.workflow_task_attempts a
for key share of a
on conflict (issue_key, id) do nothing;
