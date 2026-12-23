set local lock_timeout = '500ms';
lock table public.issues in share row exclusive mode;
alter table public.messages add column project_key text;
alter table public.messages add column owner text;
alter table public.messages add column parties text[];
alter table public.messages add column writer_session text;
alter table public.messages add column writer_generation text;
alter table public.messages add column writer_person text;
create trigger messages_keys before insert or update of issue_key, author, target, in_reply_to on public.messages
  for each row execute function public.dispatch_keys_of_message();
alter table public.messages add constraint messages_issue_project_fk
  foreign key (issue_key, project_key) references public.issues (key, project_key) on update cascade not valid;
