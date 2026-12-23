create trigger comment_block_state_keys before insert or update of comment_id on public.comment_block_state
  for each row execute function public.dispatch_keys_from_comment();
