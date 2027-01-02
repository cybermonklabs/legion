-- 20270102035839_workflow_task_wait_operator_retry.up.sql: end_reason takes operator_retry, how a
-- task wait ends when an operator retries the attempt that declared it.
--
-- The check is replaced in one statement, as 20261230125313_merge_bot_build_job_refused.up.sql
-- replaces its: drop without cascade and add check not valid are catalog-only, and the check it
-- replaces is narrower than the new one, so every stored row satisfies the new one and no later
-- validation is needed.
set local lock_timeout = '3s';
alter table public.workflow_task_waits
    -- squawk-ignore ban-drop-constraint
    drop constraint workflow_task_waits_end_reason_check,
    add constraint workflow_task_waits_end_reason_check
        check (end_reason is null or ended_at is not null and end_reason in ('deadline', 'matched', 'interrupted', 'agent_ended', 'operator_retry')) not valid;
