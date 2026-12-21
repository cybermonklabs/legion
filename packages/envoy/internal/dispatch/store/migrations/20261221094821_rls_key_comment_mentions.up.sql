create trigger comment_mentions_keys before insert or update of comment_id on public.comment_mentions
  for each row execute function public.dispatch_keys_from_comment();
