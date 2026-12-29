-- After rolling back the reader image, run the backfill down file and then this one.
set local lock_timeout = '500ms';

drop trigger workflow_task_attempt_keys_insert on public.workflow_task_attempts;
drop trigger workflow_task_attempt_keys_update on public.workflow_task_attempts;
drop trigger workflow_task_attempt_keys_delete on public.workflow_task_attempts;
drop function public.workflow_task_attempt_keys_write();
drop table public.workflow_task_attempt_keys;
delete from public.schema_migrations where version = 20261229120045;
