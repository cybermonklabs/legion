create trigger ask_followers_keys before insert or update of ask_id on public.ask_followers
  for each row execute function public.dispatch_keys_from_ask();
