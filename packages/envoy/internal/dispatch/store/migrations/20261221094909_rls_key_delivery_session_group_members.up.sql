set local lock_timeout = '500ms';
lock table public.agent_sessions in share row exclusive mode;
alter table public.delivery_session_group_members add column project_key text;
alter table public.delivery_session_group_members add column owner text;
alter table public.delivery_session_group_members add column parties text[];
create trigger delivery_session_group_members_keys before insert or update of session_id on public.delivery_session_group_members
  for each row execute function public.dispatch_keys_from_session('session_id');
alter table public.delivery_session_group_members add constraint delivery_session_group_members_session_project_fk
  foreign key (session_id, project_key) references public.agent_sessions (id, project_key) on update cascade not valid;
