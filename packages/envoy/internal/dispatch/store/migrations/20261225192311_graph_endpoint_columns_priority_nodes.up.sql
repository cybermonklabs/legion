-- Nullable graph endpoint columns on priority_nodes preserve earlier writers.
set local lock_timeout = '3s';
alter table public.priority_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
