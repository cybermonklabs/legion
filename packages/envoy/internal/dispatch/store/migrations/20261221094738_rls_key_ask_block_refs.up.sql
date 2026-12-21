alter table public.ask_block_refs add column project_key text;
alter table public.ask_block_refs add column owner text;
alter table public.ask_block_refs add column parties text[];
alter table public.ask_block_refs add column target_project_key text;
