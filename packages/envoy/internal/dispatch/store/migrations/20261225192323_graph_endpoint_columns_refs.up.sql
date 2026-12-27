-- Nullable graph endpoint columns on refs preserve earlier writers.
set local lock_timeout = '500ms';
lock table only public.refs in access exclusive mode nowait;
alter table public.refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
