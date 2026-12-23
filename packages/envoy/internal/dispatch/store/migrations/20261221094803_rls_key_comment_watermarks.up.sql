create trigger comment_watermarks_keys before insert or update of issue_key, artifact_id on public.comment_watermarks
  for each row execute function public.dispatch_keys_from_item_bookkeeping();
