create trigger ask_block_texts_keys before insert or update of ask_id on public.ask_block_texts
  for each row execute function public.dispatch_keys_from_ask();
