create trigger ask_blocks_keys before insert or update of ask_id on public.ask_blocks
  for each row execute function public.dispatch_keys_from_ask();
