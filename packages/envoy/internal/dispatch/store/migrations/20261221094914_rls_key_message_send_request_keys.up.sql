alter table public.message_send_request_keys add column project_key text;
alter table public.message_send_request_keys add column owner text;
alter table public.message_send_request_keys add column parties text[];
create trigger message_send_request_keys_keys before insert or update of message_id on public.message_send_request_keys
  for each row execute function public.dispatch_keys_from_message();
