create trigger definitions_keys before insert or update of ask_id, artifact_id on public.definitions
  for each row execute function public.dispatch_keys_of_definition();
