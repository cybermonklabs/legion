-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:9f319af2b22250d3160368dd652dade45de9d46e32044073b284f917beeee426
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:3561112213247c967621574e4b70cd86fd6146ea4a65f5fab91b6b2ab9dbc2b2
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:7cdac40ca442ef1e94e30dfe7dd0b9bf26310106ee886d7303d3986b2f185299
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:3ced5e633ffd242c51c8dffa632e4c25b0a00d159cb0eac5299f5dab96afb1e4
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:486dcb57ffcd1abbeaf11d6ff75832b2585904b5c26afa21723c501ffb0db8aa
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:5cab4db044cabb35ef13ebdb6ea2f3eede16fa0bcb6524a178298b2ca1561f14
create or replace function refs_forms_owe_deleted_ask_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'ask', gone.ask_id from gone
  where exists (select 1 from asks k where k.id = gone.ask_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger ask_block_refs_refs_forms_owed_delete after delete on ask_block_refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted_ask_block_refs();
