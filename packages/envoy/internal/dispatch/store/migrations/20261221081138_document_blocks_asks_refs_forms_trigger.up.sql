-- 20261221081138_document_blocks_asks_refs_forms_trigger.up.sql
-- Owe refs_forms_owed each ask whose block a document's block index adds or drops.
--
-- An ask a document block holds writes no reference of its own for its question: the document's
-- index owns it (refs.AskIndexedText). Whether a document still holds the block is what the
-- document's block index says (refs.AskBlockHeld, document_blocks), which the version that takes
-- the block out or puts it back writes beside the block's own edges (block_refs). A block leaves
-- in several ways the ask's row records differently or not at all - settlement retracts an open
-- ask, a person's editor takes an answered ask's block out and the row keeps its answer, a closed
-- issue's settlement retracts nothing - and the ask's own text does not change, so no trigger of
-- 20261117025902 owes it. This owes it, so the ask's question comes back as its own edge when the
-- block leaves, and goes again when the block comes back: an insert into document_blocks owes the
-- ask of each block it adds, a delete the ask of each block it drops, and an update that moves a
-- row to another document or block id the asks of both.
--
-- A row already owed has its enqueued_at moved, as 20261117025900's triggers move it: the ask's
-- index reads the block index, so a drain that listed the earlier time may have read the block
-- index before this change and leaves the row owed (refs.SettleOwed). The ask is found through
-- asks_block_id_unique (0127), keyed by the block id's hash.
--
-- The insert and delete triggers are statement triggers, so a version that writes many blocks owes
-- in one statement. An update trigger with a column list may not name a transition table, so the
-- move is a row trigger, which a write that sets neither column never fires.
--
-- The release before writes document_blocks too: what this owes for its writes it drains and
-- settles by its own rule, and that settle is relayed to refs_one_source_owed (20261221081136),
-- which this build drains. This migration takes document_blocks' SHARE ROW EXCLUSIVE trigger lock
-- alone, bounded by the migration runner's lock timeout. It rewrites no stored row.
-- Each function owes only the asks of rows typed 'ask': a block of another type carrying the same
-- id holds no ask's question, and refs.AskBlockHeld makes the same test.
create or replace function document_blocks_owe_asks_added() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from added
  join asks k on k.block_artifact_id = added.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(added.block_id) and k.block_id = added.block_id
  where added.type = 'ask'
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
create or replace function document_blocks_owe_asks_gone() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from gone
  join asks k on k.block_artifact_id = gone.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(gone.block_id) and k.block_id = gone.block_id
  where gone.type = 'ask'
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
-- A row that moves to another document or block id, or whose type leaves or takes 'ask', owes
-- the asks of both the row it was and the row it is.
create or replace function document_blocks_owe_asks_moved() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now()
  from (values (old.artifact_id, old.block_id, old.type), (new.artifact_id, new.block_id, new.type))
       moved (artifact_id, block_id, type)
  join asks k on k.block_artifact_id = moved.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(moved.block_id) and k.block_id = moved.block_id
  where moved.type = 'ask'
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
create trigger document_blocks_asks_refs_forms_added after insert on document_blocks
  referencing new table as added
  for each statement execute function document_blocks_owe_asks_added();
create trigger document_blocks_asks_refs_forms_gone after delete on document_blocks
  referencing old table as gone
  for each statement execute function document_blocks_owe_asks_gone();
create trigger document_blocks_asks_refs_forms_moved after update of artifact_id, block_id, type on document_blocks
  for each row when (old.artifact_id is distinct from new.artifact_id or old.block_id is distinct from new.block_id
    or old.type is distinct from new.type)
  execute function document_blocks_owe_asks_moved();
