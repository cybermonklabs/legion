-- 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:9f319af2b22250d3160368dd652dade45de9d46e32044073b284f917beeee426
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:3561112213247c967621574e4b70cd86fd6146ea4a65f5fab91b6b2ab9dbc2b2
-- Every delete from ask_block_refs owes refs_forms_owed (20261117025900) each ask that still
-- stands whose part edges it deleted, as 20261117025908 owes each comment, for that migration's
-- reasons. A build that predates the forms 20261117025900 names re-indexes an ask's parts - its
-- question, its options and its answer (refs.AskParts) - with the grammar it knows on every
-- transition of the ask, an answer and a resolution alike (api's closeAskTx), and deletes the part
-- edges of those forms. A resolution writes no column the asks trigger watches (20261117025902),
-- and where the question names the same target elsewhere no refs row goes with them, so this
-- delete is all such a re-index leaves to see. This build re-indexes an ask's parts only beside
-- its question and settles the row after both (the refs.PlanAskParts settlement rules below), so
-- only a delete by a build that does not settle this table stays owed.
-- A statement trigger over the deleted rows, whose insert keeps an owed row's enqueued_at, and a
-- delete that cascades from the ask's own delete owes nothing (20261117025907's rules).
-- Its own migration, so the transaction holds ask_block_refs' lock alone (0153's precedent).
--
-- If the question's references were reconciled first, `refs.PlanAskParts` is queued with
-- `refs.ItemIndexing.SettlingForms`. An answer, resolution, restoration or owed ask-block index
-- can instead queue the parts alone. It then reconciles the question after the parts and settles
-- there. The owed ask-block index (`refs.planAskIfOwed`) always reconciles the question. An
-- answer, resolution or restoration (`docs.planAskPartsCounted`) queues no reconciliation where
-- the question still cites exactly what the transaction's read of the ask found; the parts
-- index's last statement then settles the forms and whole-grammar queues (`SettlingForms`,
-- `SettlingGrammar`).
-- The relayed queues are settled in the following statement, after the forms delete relays them.
--
-- Other settlement and drain ordering:
-- `20261117025907_block_refs_refs_forms_delete_trigger.up.sql`.
-- This migration touches no stored row.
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
