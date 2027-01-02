-- The trigger on request_keys refuses the key of a report that has an answer under one constraint name for both kinds
-- of answers.
--
-- No .down.sql: each release from legion-envoy-vX.Y.Z on looks for this name, and the rollback floor is no older.
create or replace function public.refuse_reclaim_of_run_report_key() returns trigger
language plpgsql as $$
begin
    if exists (select from public.workflow_run_report_answers
               where key_owner = new.login and request_key = new.idempotency_key) then
        raise check_violation using constraint = 'workflow_run_report_answer_key',
            message = 'this report key already holds a durable answer';
    end if;
    return new;
end;
$$;
