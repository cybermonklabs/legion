-- Ends the copy of the keys of workflow_task_attempts: the function of its three triggers does nothing from here on,
-- and a later migration drops the copy. A delete of an attempt that runs while the copy goes would fail otherwise.
--
-- The copy is compared first, and a difference stops the release with nothing changed. An attempt without a row in the
-- copy is no difference while the fill is not done, because only an earlier release runs that fill. One statement reads
-- both tables, and each write of an attempt commits with its keys, so the comparison needs no lock.
--
-- No .down.sql: no release at or above the rollback floor reads the copy.
do $$
begin
    if exists (
           select issue_key, id, task_id, task_key, started_at, plan_id, team_project from public.workflow_task_attempt_keys
           except
           select issue_key, id, task_id, task_key, started_at, plan_id, team_project from public.workflow_task_attempts)
       or (exists (select from public.workflow_task_attempt_keys_fill where done)
           and (select count(*) from public.workflow_task_attempts) <> (select count(*) from public.workflow_task_attempt_keys)) then
        raise exception 'workflow_task_attempt_keys differs from workflow_task_attempts';
    end if;
end
$$;

create or replace function public.workflow_task_attempt_keys_write() returns trigger
language plpgsql
set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
begin
  return null;
end
$$;
