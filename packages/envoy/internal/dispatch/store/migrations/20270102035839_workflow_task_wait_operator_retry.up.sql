set local lock_timeout = '3s';
alter table public.workflow_task_waits
    drop constraint workflow_task_waits_end_reason_check,
    add constraint workflow_task_waits_end_reason_check
        check (end_reason is null or ended_at is not null and end_reason in ('deadline', 'matched', 'interrupted', 'agent_ended', 'operator_retry')) not valid;
