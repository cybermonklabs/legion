alter table public.comment_thread_follows add column project_key text;
alter table public.comment_thread_follows add column owner text;
alter table public.comment_thread_follows add column parties text[];
