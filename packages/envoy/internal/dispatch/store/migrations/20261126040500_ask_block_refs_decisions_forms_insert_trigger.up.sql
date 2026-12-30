-- replaces: 20261126040500_ask_block_refs_decisions_forms_insert_trigger.up.sql sha256:e8f509744c266ab2517bb3049eaee90d23dc5917a7c92e21f1962711c9d1fc6e
-- replaces: 20261126040500_ask_block_refs_decisions_forms_insert_trigger.up.sql sha256:138e3a4bb86af55dcf6a5dddc2763a4d7e8f758c438e7e2016617309415f48e3
-- replaces: 20261126040500_ask_block_refs_decisions_forms_insert_trigger.up.sql sha256:656d5f522504d92d36fdf0a339535d2ed6cc81ef6529f773198b9367fc5bda80
create or replace function refs_decisions_forms_owe_inserted_ask_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'ask', fresh.ask_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger ask_block_refs_decisions_forms_owed_insert after insert on ask_block_refs
  referencing new table as fresh
  for each statement execute function refs_decisions_forms_owe_inserted_ask_block_refs();
