create trigger ask_block_refs_keys before insert or update of ask_id, to_kind, to_id on public.ask_block_refs
  for each row execute function public.dispatch_keys_from_ask();
