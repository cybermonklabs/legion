create trigger comment_thread_follows_keys before insert or update of comment_id on public.comment_thread_follows
  for each row execute function public.dispatch_keys_from_comment();
