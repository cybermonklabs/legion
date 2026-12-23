set local lock_timeout = '500ms';
lock table public.agent_sessions in share row exclusive mode;
alter table public.session_titles add column project_key text;
alter table public.session_titles add column owner text;
alter table public.session_titles add column parties text[];
create trigger session_titles_keys before insert or update of session_id on public.session_titles
  for each row execute function public.dispatch_keys_from_session('session_id');
alter table public.session_titles add constraint session_titles_session_project_fk
  foreign key (session_id, project_key) references public.agent_sessions (id, project_key) on update cascade not valid;
