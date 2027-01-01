-- At each of the two addresses of a report, one trigger on request_keys refuses the key of a report whose
-- answer stands in workflow_run_report_answers, in place of a trigger for the refusals and one for the receipts.
-- It raises the name of the constraint that legion-envoy-v65.6.0 looks for with each kind of answer.
--
-- request_keys gets a row for each write of a client, so this migration takes that one lock and waits
-- for it: a lock that does not wait would need a moment without an open write.
set local lock_timeout = '3s';
lock table public.request_keys in access exclusive mode;

create or replace function public.refuse_reclaim_of_run_report_key() returns trigger
language plpgsql as $$
declare
    receipt boolean;
begin
    select receipt_id is not null into receipt from public.workflow_run_report_answers
     where key_owner = new.login and request_key = new.idempotency_key;
    if found then
        raise check_violation using
            constraint = case when receipt then 'workflow_run_report_acceptance_key' else 'workflow_run_report_refusal_key' end,
            message = 'this report key already holds a durable answer';
    end if;
    return new;
end;
$$;

drop trigger workflow_run_report_acceptance_key on public.request_keys;
drop trigger workflow_run_report_acceptance_key_internal on public.request_keys;

-- The two removed triggers were its only callers.
-- squawk-ignore ban-drop-function
drop function public.refuse_reclaim_of_run_report_acceptance_key();
