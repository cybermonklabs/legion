-- Nullable graph endpoint columns on workflow_tuples preserve earlier writers.
set local lock_timeout = '3s';
alter table public.workflow_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
