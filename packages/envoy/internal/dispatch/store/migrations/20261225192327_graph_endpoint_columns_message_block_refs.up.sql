-- Nullable graph endpoint columns on message_block_refs preserve earlier writers.
set local lock_timeout = '500ms';
lock table only public.message_block_refs in access exclusive mode nowait;
alter table public.message_block_refs
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_key text;
