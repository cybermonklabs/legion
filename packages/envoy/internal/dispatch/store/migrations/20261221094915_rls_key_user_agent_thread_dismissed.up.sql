alter table public.user_agent_thread_dismissed add column project_key text;
alter table public.user_agent_thread_dismissed add column owner text;
alter table public.user_agent_thread_dismissed add column parties text[];
create trigger user_agent_thread_dismissed_keys before insert or update of message_id on public.user_agent_thread_dismissed
  for each row execute function public.dispatch_keys_from_message();
