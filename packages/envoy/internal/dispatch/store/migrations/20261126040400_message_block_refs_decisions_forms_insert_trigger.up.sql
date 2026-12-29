-- replaces: 20261126040400_message_block_refs_decisions_forms_insert_trigger.up.sql sha256:9fb4040d56517c0724fe48125b2275aa54842e14a8610b5df60dc1c83b32a808
-- replaces: 20261126040400_message_block_refs_decisions_forms_insert_trigger.up.sql sha256:60e810fc96723100783741bccac046a7ee06881b3cd9e6d850fbbe24333affff
-- replaces: 20261126040400_message_block_refs_decisions_forms_insert_trigger.up.sql sha256:cbb8ce9c25489a2daff0d1de1ad722b2022d849e72311e01ea889f4fb17e1f72
create or replace function refs_decisions_forms_owe_inserted_message_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select distinct 'message', fresh.message_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
    and exists (select 1 from messages m where m.id = fresh.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger message_block_refs_decisions_forms_owed_insert after insert on message_block_refs
  referencing new table as fresh
  for each statement execute function refs_decisions_forms_owe_inserted_message_block_refs();
