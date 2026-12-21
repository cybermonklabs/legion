create trigger comment_blocks_keys before insert or update of comment_id on public.comment_blocks
  for each row execute function public.dispatch_keys_from_comment();
