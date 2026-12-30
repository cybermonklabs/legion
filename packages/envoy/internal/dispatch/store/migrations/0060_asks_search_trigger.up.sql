-- replaces: 0060_asks_search_trigger.up.sql sha256:c252e3742fb90f004d0dea54c2ff56f378dc6f481c776f60deb5fffaa44be8e3
-- replaces: 0060_asks_search_trigger.up.sql sha256:3376785822ec0a58c26ee73b2107fd930c8bf9565132058a623a2261dbdb82f9
-- replaces: 0060_asks_search_trigger.up.sql sha256:08b363c5888b43d8a66d4c9507c4cf005c8f5582f7c12fd603114088907887bd
alter table asks alter column search drop expression;
create function asks_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', search_text(new.question || ' ' || ask_search_suffix(new.options, new.answer)));
  return new;
end $$;
create trigger asks_search before insert or update of question, options, answer on asks
  for each row execute function asks_search();
