-- A declared task wait keeps two more facts. own_job says whether the agent waits for a background
-- job of its own in its pod, so that the daemon can end the wait when that agent has ended.
-- end_reason says how the wait ended: its time was over (deadline), what it waited for came
-- (matched), a turn of the agent ended it early (interrupted), or the agent ended while it waited for
-- a background job of its own (agent_ended).
--
-- Null is "not known" in both, as for every wait stored before this migration. The columns are
-- nullable and have no default, since an earlier build writes this table without them. The check is
-- not valid, so it reads no stored row and refuses every row written after it.
set local lock_timeout = '3s';
alter table public.workflow_task_waits
    add column own_job boolean,
    add column end_reason text,
    add constraint workflow_task_waits_end_reason_check
        check (end_reason is null or ended_at is not null and end_reason in ('deadline', 'matched', 'interrupted', 'agent_ended')) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (end_reason, own_job) on public.workflow_task_waits to dispatch_reader;
  end if;
end
$$;
