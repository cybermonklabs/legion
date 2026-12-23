create trigger asks_keys before insert or update of issue_key, artifact_id, author, asked_of, answer on public.asks
  for each row execute function public.dispatch_keys_from_issue_or_artifact();
