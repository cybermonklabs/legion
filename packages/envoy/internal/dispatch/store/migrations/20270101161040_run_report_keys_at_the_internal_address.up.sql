-- 20270101161040_run_report_keys_at_the_internal_address.up.sql: a report's key that holds a durable decision takes no
-- ordinary claim at the report's internal address either. A claim stores the method and the path that were sent, and
-- the two triggers that refuse it fire for the address under /api/v2 alone. They stay as they are, and two more run
-- their functions for the internal address, where the release before this one serves no report. No row is read or written.
set local lock_timeout = '3s';
create trigger workflow_run_report_acceptance_key_internal
    before insert on public.request_keys for each row
    when (new.method = 'POST' and new.path ~ '^/api/internal/issues/[^/]+/runs/[^/]+/reports$')
    execute function public.refuse_reclaim_of_run_report_acceptance_key();
create trigger workflow_run_report_refusal_key_internal
    before insert on public.request_keys for each row
    when (new.method = 'POST' and new.path ~ '^/api/internal/issues/[^/]+/runs/[^/]+/reports$')
    execute function public.refuse_reclaim_of_run_report_key();
