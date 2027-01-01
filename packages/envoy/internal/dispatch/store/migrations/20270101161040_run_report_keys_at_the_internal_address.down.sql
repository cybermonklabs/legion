-- Lets a report's key that holds a durable decision take an ordinary claim at the report's internal address.
set local lock_timeout = '3s';
drop trigger workflow_run_report_acceptance_key_internal on public.request_keys;
drop trigger workflow_run_report_refusal_key_internal on public.request_keys;
delete from public.schema_migrations where version = 20270101161040;
