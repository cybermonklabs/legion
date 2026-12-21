create trigger ask_rewrites_keys before insert or update of ask_id on public.ask_rewrites
  for each row execute function public.dispatch_keys_from_ask();
