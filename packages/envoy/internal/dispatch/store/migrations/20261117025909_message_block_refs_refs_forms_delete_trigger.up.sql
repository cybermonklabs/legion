-- 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:fed40ca833f45f1cd298d8000b18589eb281fcc1e51def614bc1945966f53734
-- replaces: 20261117025909_message_block_refs_refs_forms_delete_trigger.up.sql sha256:59363ea10a92e6c80e981cb33945521efeb96327a9d01ba23f741c9162c89879
-- Every delete from message_block_refs owes refs_forms_owed (20261117025900) each issue message
-- whose block edges it deleted, as 20261117025908 owes each comment, for that migration's reasons.
-- A direct message holds no block edge and is indexed by nothing, so only a message with an issue
-- is owed, the messages 20261117025903 and the seed owe. This build re-indexes a message's blocks
-- only beside its references and settles the row after both (refs.replaceRefs, after
-- refs.IndexItem), so only a delete by a build that does not settle this table stays owed.
-- A statement trigger over the deleted rows, whose insert keeps an owed row's enqueued_at, and a
-- delete that cascades from the message's own delete owes nothing (20261117025907's rules).
-- Its own migration, so the transaction holds message_block_refs' lock alone (0153's precedent).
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
--
-- This release settles a source's row only in a transaction that indexed the source's whole text,
-- its blocks too, after every delete that index made:
-- `refs.replaceRefs` after the block index the same write made before it, an ask's parts index
-- after its question (`refs.PlanAskParts` queued with `ItemIndexing.SettlingForms`, and the
-- question reconciled after the parts on a write that holds the parts alone, as an answer, a
-- resolution and the block index of an owed ask do), a gone source's re-index and
-- `refs.ForgetDocument` after their delete, and `rebuild-refs`' orphan sweep, which deletes the
-- edges of every gone source and then what the queue holds for every gone source, in one
-- transaction.
-- A write that leaves the source's blocks for later settles nothing of this queue: `rebuild-refs`'
-- re-index of each source, and a document version with no rendering, leave the source owed until
-- this release's own block index of it, which a process of the previous release may otherwise take
-- and write without these forms.
-- So only a delete by a build that does not settle the queue, or a write of this release that left
-- the blocks to its block index, leaves a source owed.
-- The server drains the queue itself, in a duty of its own
-- (`docs.Service.RunRefsFormsReconciliation`, lease `refs-forms-store`,
-- `packages/envoy/AGENTS.md`), so the edges of these forms in text stored before this release, or
-- rewritten by the release before it, appear with no edit and no command run.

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
