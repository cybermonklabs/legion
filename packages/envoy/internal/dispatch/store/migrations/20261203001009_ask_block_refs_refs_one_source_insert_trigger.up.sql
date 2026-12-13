-- 20261203001009_ask_block_refs_refs_one_source_insert_trigger.up.sql
-- Every insert into ask_block_refs owes refs_one_source_owed (20261203001000) each ask whose
-- part edges it wrote, as 20261203001007 owes each comment, for that migration's reasons. A
-- build that predates the one-source rule re-indexes an ask's parts - its question, its options
-- and its answer (refs.AskParts) - with the rule it knows on every transition of the ask, an
-- answer and a resolution alike (api's closeAskTx), and writes back the question's and the
-- options' part edges, which this build leaves to the document's block for an ask a block holds.
-- A resolution writes no column the asks trigger watches (20261203001002), so this insert is all
-- such a re-index leaves to see. This build re-indexes an ask's parts only beside its question
-- and settles the row after both (refs.IndexAskParts), so only an insert by a build that does
-- not settle this table stays owed.
-- A statement trigger over the inserted rows, whose insert keeps an owed row's enqueued_at, a
-- row written for an ask that is gone owes nothing, and the rows are made distinct before that
-- probe (20261203001006's rules).
-- Its own migration, so the transaction holds ask_block_refs' lock alone (20261117025910's
-- precedent).
create or replace function refs_one_source_owe_added_ask_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select 'ask', owed.ask_id from (select distinct ask_id from added) as owed
  where exists (select 1 from asks k where k.id = owed.ask_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger ask_block_refs_refs_one_source_owed_insert after insert on ask_block_refs
  referencing new table as added
  for each statement execute function refs_one_source_owe_added_ask_block_refs();
