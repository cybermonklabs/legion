alter table public.message_block_refs add column project_key text;
alter table public.message_block_refs add column owner text;
alter table public.message_block_refs add column parties text[];
alter table public.message_block_refs add column target_project_key text;
create trigger message_block_refs_keys before insert or update of message_id, to_kind, to_id on public.message_block_refs
  for each row execute function public.dispatch_keys_from_message();
