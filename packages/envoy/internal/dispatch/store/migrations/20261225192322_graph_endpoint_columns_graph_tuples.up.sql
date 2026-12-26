-- Nullable graph endpoint columns on graph_tuples preserve earlier writers.
set local lock_timeout = '500ms';
lock table only public.graph_tuples in access exclusive mode nowait;
alter table public.graph_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[],
  add column copied_project_keys text[];
