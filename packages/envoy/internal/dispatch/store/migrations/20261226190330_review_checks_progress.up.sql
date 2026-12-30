-- A waiting review owes a read of the exact launch head's normalized CI generation.
-- Ordinary check marks may be consumed by a previous Dispatch build during a roll.
alter table workflow_run_reports add column review_check_generation bigint;

create view workflow_review_checks_owed as
select r.issue_key, r.id as receipt, evidence.generation
from workflow_run_reports r
join workflow_run_launches l using (issue_key, run_id, launch)
join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key and s.attempt = a.id
cross join lateral ci_window_evidence_stamp(l.placement->>'repository', r.commit_id) evidence
where r.task_decision = 'waiting' and r.verdict = 'pass' and r.state in ('accepted', 'applied')
  and r.commit_id <> '' and r.commit_id = l.placement->>'revision'
  and coalesce(l.placement->>'repository', '') <> '' and not l.retired
  and s.closed_at is null and not s.cancelled
  and (a.task->>'role' = 'reviewer' or a.task->>'type' in ('review', 'reviewing'))
  and coalesce(a.task->>'role', '') not in ('acceptance', 'tester')
  and a.task->>'type' is distinct from 'testing'
  and r.review_check_generation is distinct from evidence.generation;

-- The old CI writer already advances this table. Notify once per transaction so a completion
-- observed before the report commits also wakes the settler, independent of transient issue marks.
create function workflow_review_checks_notify() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_check_states_owed', 'review_checks');
    return null;
end $$;

create trigger workflow_review_checks_notify after insert or update on ci_head_evidence
for each statement execute function workflow_review_checks_notify();
