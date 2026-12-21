create trigger ask_block_state_keys before insert or update of ask_id on public.ask_block_state
  for each row execute function public.dispatch_keys_from_ask();
