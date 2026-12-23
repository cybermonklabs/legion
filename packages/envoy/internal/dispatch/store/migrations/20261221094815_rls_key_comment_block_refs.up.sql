create trigger comment_block_refs_keys before insert or update of comment_id, to_kind, to_id on public.comment_block_refs
  for each row execute function public.dispatch_keys_from_comment();
