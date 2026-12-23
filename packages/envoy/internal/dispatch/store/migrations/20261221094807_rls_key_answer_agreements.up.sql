create trigger answer_agreements_keys before insert or update of ask_id, answer_event_id, login on public.answer_agreements
  for each row execute function public.dispatch_keys_from_ask();
