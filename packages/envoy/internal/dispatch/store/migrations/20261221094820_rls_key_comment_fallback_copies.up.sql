create trigger comment_fallback_copies_keys before insert or update of comment_id on public.comment_fallback_copies
  for each row execute function public.dispatch_keys_from_comment();
