create trigger comment_block_texts_keys before insert or update of comment_id on public.comment_block_texts
  for each row execute function public.dispatch_keys_from_comment();
