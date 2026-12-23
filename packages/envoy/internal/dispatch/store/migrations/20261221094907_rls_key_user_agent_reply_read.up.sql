set local lock_timeout = '500ms';
lock table public.agent_sessions in share row exclusive mode;
alter table public.user_agent_reply_read add column project_key text;
alter table public.user_agent_reply_read add column owner text;
alter table public.user_agent_reply_read add column parties text[];
create trigger user_agent_reply_read_keys before insert or update of session_id on public.user_agent_reply_read
  for each row execute function public.dispatch_keys_from_session('session_id');
alter table public.user_agent_reply_read add constraint user_agent_reply_read_session_project_fk
  foreign key (session_id, project_key) references public.agent_sessions (id, project_key) on update cascade not valid;
