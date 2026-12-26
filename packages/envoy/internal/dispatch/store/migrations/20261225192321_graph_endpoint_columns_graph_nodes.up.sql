-- Nullable graph endpoint columns on graph_nodes preserve earlier writers.
set local lock_timeout = '500ms';
lock table only public.graph_nodes in access exclusive mode nowait;
alter table public.graph_nodes
  add column subject_project text,
  add column owner text,
  add column subject_parties text[],
  add column target_project_keys text[],
  add column copied_project_keys text[];
