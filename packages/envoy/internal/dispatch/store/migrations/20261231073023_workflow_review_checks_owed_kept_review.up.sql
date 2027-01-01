-- A released review that passed while its checks still ran stays the task's result: Open keeps it as the
-- slot's result_attempt and retires its launch. Its checks still owe it a read, so the view also lists it.
-- The columns and their order stay, so the previous build reads the view as before. The change waits for
-- the open reads of the view, so a try gives up after three seconds and the runner tries again.
set local lock_timeout = '3s';

create or replace view workflow_review_checks_owed with (security_invoker = on) as
select r.issue_key, r.id as receipt, evidence.generation
from workflow_run_reports r
join workflow_run_launches l using (issue_key, run_id, launch)
join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
  and (s.attempt = a.id or s.attempt is null and s.result_attempt = a.id)
cross join lateral ci_window_evidence_stamp(l.placement->>'repository', r.commit_id) evidence
where r.task_decision = 'waiting' and r.verdict = 'pass' and r.state in ('accepted', 'applied')
  and r.commit_id <> '' and r.commit_id = l.placement->>'revision'
  and coalesce(l.placement->>'repository', '') <> '' and (not l.retired or s.attempt is null)
  and s.closed_at is null and not s.cancelled
  and (a.task->>'role' = 'reviewer' or a.task->>'type' in ('review', 'reviewing'))
  and coalesce(a.task->>'role', '') not in ('acceptance', 'tester')
  and a.task->>'type' is distinct from 'testing'
  and r.review_check_generation is distinct from evidence.generation;
