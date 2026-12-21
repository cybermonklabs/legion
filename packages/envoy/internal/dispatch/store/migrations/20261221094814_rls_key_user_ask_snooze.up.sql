create trigger user_ask_snooze_keys before insert or update of ask_id on public.user_ask_snooze
  for each row execute function public.dispatch_keys_from_ask();
