-- 20261203001006_block_refs_refs_one_source_insert_trigger.up.sql
-- Every insert into block_refs owes refs_one_source_owed (20261203001000) each document whose
-- block edges it wrote, as 20261203001005 owes each source an insert into refs touches. A build
-- that predates the one-source rule re-indexes a document's blocks with the rule it knows and
-- writes back the block edges of a key in code and of an ask opener's answer, and such a
-- re-index need write no version (20261203001004) and insert no refs row (20261203001005): its
-- block-index pass re-indexes a document no write changed, and a text that names one issue
-- twice, once in code and once in prose (`` `CORE-1` `` ... `CORE-1`), keeps its refs row, which
-- the prose still writes, while the block holding the code span gains one of its own.
-- This build re-indexes a document's blocks only beside its references, and settles the row
-- after both inserts, in the same transaction (refs.replaceRefs, after refs.IndexBlocks), so
-- only an insert by a build that does not settle this table stays owed.
--
-- A statement trigger over the inserted rows, whose insert keeps an owed row's enqueued_at (`do
-- nothing`), for 20261203001005's reasons. A row written for a document that is gone owes
-- nothing: a gone document owes no text. The inserted rows are made distinct before that probe,
-- so a statement that wrote every block edge of one document reads the artifacts table once.
-- Its own migration, so the transaction holds block_refs' lock alone, for milliseconds
-- (20261117025907's precedent).
create or replace function refs_one_source_owe_added_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_one_source_owed (kind, id)
  select 'artifact', owed.artifact_id from (select distinct artifact_id from added) as owed
  where exists (select 1 from artifacts a where a.id = owed.artifact_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger block_refs_refs_one_source_owed_insert after insert on block_refs
  referencing new table as added
  for each statement execute function refs_one_source_owe_added_block_refs();
