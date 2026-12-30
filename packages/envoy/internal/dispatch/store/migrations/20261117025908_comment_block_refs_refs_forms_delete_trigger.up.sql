-- replaces: 20261117025908_comment_block_refs_refs_forms_delete_trigger.up.sql sha256:82765d72a620391534ed1f386f6a8c509d804bf60d014676b8dfe21f4338f5a4
-- replaces: 20261117025908_comment_block_refs_refs_forms_delete_trigger.up.sql sha256:46395f41b3bd8c2f38f7676048ed6757ca974d51de90dab15eccc4767cef39b5
-- replaces: 20261117025908_comment_block_refs_refs_forms_delete_trigger.up.sql sha256:36e9ecb6698484253fd9f52559c38fc9250fd79d7aad2b980135d17293477893
-- replaces: 20261117025908_comment_block_refs_refs_forms_delete_trigger.up.sql sha256:ae93caf8f13f1112a5a8ea14761c5f33c8548edeb2df5f7b8e3acac25f9e751f
create or replace function refs_forms_owe_deleted_comment_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'comment', gone.comment_id from gone
  where exists (select 1 from comments c where c.id = gone.comment_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger comment_block_refs_refs_forms_owed_delete after delete on comment_block_refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted_comment_block_refs();
