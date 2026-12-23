create trigger comment_list_marks_keys before insert or update of issue_key, artifact_id on public.comment_list_marks
  for each row execute function public.dispatch_keys_from_item_bookkeeping();
