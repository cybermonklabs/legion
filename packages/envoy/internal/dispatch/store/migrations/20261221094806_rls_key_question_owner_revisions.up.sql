create trigger question_owner_revisions_keys before insert or update of issue_key, artifact_id on public.question_owner_revisions
  for each row execute function public.dispatch_keys_from_item_bookkeeping();
