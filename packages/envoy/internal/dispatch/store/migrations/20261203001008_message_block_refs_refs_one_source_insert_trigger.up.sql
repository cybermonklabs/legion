-- 20261203001008_message_block_refs_refs_one_source_insert_trigger.up.sql
-- Every insert into message_block_refs owes refs_one_source_owed (20261203001000) each issue
-- message whose block edges it wrote, as 20261203001007 owes each comment, for that migration's
-- reasons. A direct message holds no block edge and is indexed by nothing, so only a message
-- with an issue is owed, the messages 20261203001003 and the seed owe. This build re-indexes a
-- message's blocks only beside its references and settles the row after both
-- (refs.replaceRefs, after refs.IndexItem), so only an insert by a build that does not settle
-- this table stays owed.
-- A statement trigger over the inserted rows, whose insert keeps an owed row's enqueued_at, a
-- row written for a message that is gone owes nothing, and the rows are made distinct before
-- that probe (20261203001006's rules).
-- Its own migration, so the transaction holds message_block_refs' lock alone (20261117025909's
-- precedent).
create or replace function refs_one_source_owe_added_message_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select 'message', owed.message_id from (select distinct message_id from added) as owed
  where exists (select 1 from messages m where m.id = owed.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger message_block_refs_refs_one_source_owed_insert after insert on message_block_refs
  referencing new table as added
  for each statement execute function refs_one_source_owe_added_message_block_refs();
