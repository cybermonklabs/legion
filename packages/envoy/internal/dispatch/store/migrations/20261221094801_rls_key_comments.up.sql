create trigger comments_keys before insert or update of issue_key, artifact_id on public.comments
  for each row execute function public.dispatch_keys_from_issue_or_artifact();
