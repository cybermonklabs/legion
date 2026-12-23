create trigger search_term_queue_keys before insert or update of kind, issue_key, artifact_id, item_id on public.search_term_queue
  for each row execute function public.dispatch_keys_of_search_term_queue();
