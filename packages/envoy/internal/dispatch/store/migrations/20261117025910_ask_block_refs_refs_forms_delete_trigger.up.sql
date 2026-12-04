-- 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql sha256:9f319af2b22250d3160368dd652dade45de9d46e32044073b284f917beeee426
-- Every delete from ask_block_refs owes refs_forms_owed (20261117025900) each ask whose part edges
-- it deleted, as 20261117025908 owes each comment, for that migration's reasons. A build that
-- predates the forms 20261117025900 names re-indexes an ask's parts - its question, its options and
-- its answer (refs.AskParts) - with the grammar it knows on every transition of the ask, an answer
-- and a resolution alike (api's closeAskTx), and deletes the part edges of those forms. A
-- resolution writes no column the asks trigger watches (20261117025902), and where the question
-- names the same target elsewhere no refs row goes with them, so this delete is all such a
-- re-index leaves to see. This build re-indexes an ask's parts only beside its question and settles
-- the row after both (refs.IndexAskParts), so only a delete by a build that does not settle this
-- table stays owed.
-- A statement trigger over the deleted rows, whose insert keeps an owed row's enqueued_at, and a
-- delete that cascades from the ask's own delete owes nothing (20261117025907's rules).
-- Its own migration, so the transaction holds ask_block_refs' lock alone (0153's precedent).
--
-- Migrations `20261117025907_block_refs_refs_forms_delete_trigger`,
-- `20261117025908_comment_block_refs_refs_forms_delete_trigger`,
-- `20261117025909_message_block_refs_refs_forms_delete_trigger` and
-- `20261117025910_ask_block_refs_refs_forms_delete_trigger` also owe a source after a delete from
-- its block reference table, through one statement trigger per table.
--
-- For example, a bare `CORE-1` in one block and `dispatch://CORE-1/plan` in another keep the `refs`
-- edge because the bare key still finds it, while the block holding the tab address loses its own.
--
-- If the question's references were reconciled first, `refs.PlanAskParts` is queued with
-- `refs.ItemIndexing.SettlingForms`. An answer, resolution or owed ask-block index can instead
-- queue the parts alone; it then reconciles the question after the parts and settles there.
--
-- A write that leaves blocks for later, such as `rebuild-refs`' per-source pass, does not settle
-- the queue. An older process may index those deferred blocks without these forms. The row stays
-- owed until a build that reads the forms indexes all the text and blocks after its deletes.
--
-- A gone source's re-index settles its queue row after its delete. The `rebuild-refs` orphan sweep
-- deletes every gone source's edges and then its queue row in one transaction.
--
-- Each migration touches no stored row; each census answers `0`. The server drains the queue in
-- `docs.Service.RunRefsFormsReconciliation`, under its own `refs-forms` lease. Edges for these
-- forms in text stored before the release or rewritten by the preceding release appear with no edit
-- or command run.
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
