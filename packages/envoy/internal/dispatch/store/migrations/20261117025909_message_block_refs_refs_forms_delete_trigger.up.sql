-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:fed40ca833f45f1cd298d8000b18589eb281fcc1e51def614bc1945966f53734
-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:59363ea10a92e6c80e981cb33945521efeb96327a9d01ba23f741c9162c89879
-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:3a84077dd00eed82880683d899877385d5d85a9021bbb31ea739745faecb7437
-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:1ebe369873dffaa8b18f8ae2c82438bb7387ef7308a5d925b5fadf33b14a07b4
create or replace function refs_forms_owe_deleted_message_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'message', gone.message_id from gone
  where exists (select 1 from messages m where m.id = gone.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger message_block_refs_refs_forms_owed_delete after delete on message_block_refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted_message_block_refs();
