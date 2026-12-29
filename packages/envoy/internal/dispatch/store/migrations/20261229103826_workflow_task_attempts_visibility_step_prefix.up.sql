-- pgmigrate:non-transactional
-- Read plan and project visibility by attempt identity before loading its body.
create index concurrently if not exists workflow_task_attempts_visibility_step_prefix
    on public.workflow_task_attempts (issue_key, id)
    include (plan_id, team_project) where plan_id <> '';
