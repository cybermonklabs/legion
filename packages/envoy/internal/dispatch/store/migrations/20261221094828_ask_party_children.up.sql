-- Changing the named addressee or answer also changes the keys of existing ask children.
create trigger asks_rekey_party_children after update of author, asked_of, answer on public.asks
  for each row when (old.parties is distinct from new.parties or old.asked_of is distinct from new.asked_of)
  execute function public.dispatch_rekey_ask_party_children();
