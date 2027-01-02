-- Revisit live tester receipts accepted before Dispatch pinned the head of their launch's pull request.

select public.check_scope_owe_issue(candidates.issue_key)
from (
  select distinct r.issue_key
  from public.workflow_run_reports r
  join public.workflow_run_launches l using (issue_key, run_id, launch)
  join public.workflow_task_slots s on (s.issue_key, s.attempt) = (r.issue_key, r.run_id)
  join public.workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.run_id)
  join public.issues i on i.key = r.issue_key
  join public.schema_migrations fixed on fixed.version = 20270102081024
  join public.schema_migrations tested on tested.version = 20261231045220
  join public.events e on e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
    and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text
  where r.task_decision = 'waiting' and r.state in ('accepted', 'applied')
    and r.commit_id = ''
    and coalesce(r.check_serial, 0) = 0 and not r.awaiting_tested_pull_head
    and (r.tested_commit is null or r.tested_commit = l.placement->>'revision')
    and e.created_at >= tested.applied_at and e.created_at < fixed.applied_at
    and l.placement->>'repository_id' ~ '^[1-9][0-9]*$'
    and l.placement->>'pull_id' ~ '^[1-9][0-9]*$'
    and l.placement->>'pull_request' ~ '^[1-9][0-9]*$'
    and i.closed_at is null and s.closed_at is null and not s.cancelled and not l.retired
    and a.task->'revoked_by_fold' is distinct from 'true'::jsonb
    and (a.task->>'role' = 'tester' or a.task->>'type' = 'testing')
    and not exists (select from public.workflow_run_launches n
      where (n.issue_key, n.run_id) = (l.issue_key, l.run_id) and n.launch > l.launch)
  order by r.issue_key
) candidates;
