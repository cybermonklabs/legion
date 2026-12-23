alter table public.message_deliveries add column project_key text;
alter table public.message_deliveries add column owner text;
alter table public.message_deliveries add column parties text[];
create trigger message_deliveries_keys before insert or update of message_id on public.message_deliveries
  for each row execute function public.dispatch_keys_from_message();
