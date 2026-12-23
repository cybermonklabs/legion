alter table public.post_body_history add column project_key text;
alter table public.post_body_history add column owner text;
alter table public.post_body_history add column parties text[];
create trigger post_body_history_keys before insert or update of comment_id, message_id on public.post_body_history
  for each row execute function public.dispatch_keys_from_post();
