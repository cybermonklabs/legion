-- Run it only once no process serves a build that writes retired_at. The times that it holds are lost.
set local lock_timeout = '3s';
alter table public.workflow_run_launches drop column if exists retired_at;
