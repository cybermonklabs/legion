alter table public.broadcasts add column project_key text;
alter table public.broadcasts add column owner text;
alter table public.broadcasts add column parties text[];
alter table public.broadcasts add column target_project_keys text[] not null default '{}';
alter table public.broadcasts add column writer_session text;
alter table public.broadcasts add column writer_generation text;
alter table public.broadcasts add column writer_person text;
create trigger broadcasts_keys before insert or update of author on public.broadcasts
  for each row execute function public.dispatch_keys_of_broadcast();
