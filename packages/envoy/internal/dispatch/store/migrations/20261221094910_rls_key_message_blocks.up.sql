alter table public.message_blocks add column project_key text;
alter table public.message_blocks add column owner text;
alter table public.message_blocks add column parties text[];
create trigger message_blocks_keys before insert or update of message_id on public.message_blocks
  for each row execute function public.dispatch_keys_from_message();
