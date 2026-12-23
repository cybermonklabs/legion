alter table public.message_block_state add column project_key text;
alter table public.message_block_state add column owner text;
alter table public.message_block_state add column parties text[];
create trigger message_block_state_keys before insert or update of message_id on public.message_block_state
  for each row execute function public.dispatch_keys_from_message();
