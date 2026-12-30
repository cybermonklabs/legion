-- replaces: 20261126040200_block_refs_decisions_forms_insert_trigger.up.sql sha256:b27d4b8252075a07937b5c9147380d13c36246aabe1d9cb7f1de3e67a7a4f326
-- replaces: 20261126040200_block_refs_decisions_forms_insert_trigger.up.sql sha256:a34beee2aaf674ee94d9d0f76815bedc359928069533e522e41ac98cafc152a4
-- replaces: 20261126040200_block_refs_decisions_forms_insert_trigger.up.sql sha256:955960461d86062d08ee437144525a4151436e8e57e267f3987f03c8fd56d41c
create or replace function refs_decisions_forms_owe_inserted_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'artifact', fresh.artifact_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger block_refs_decisions_forms_owed_insert after insert on block_refs
  referencing new table as fresh
  for each statement execute function refs_decisions_forms_owe_inserted_block_refs();
