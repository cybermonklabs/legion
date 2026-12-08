-- 20261117025907_block_refs_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:ff66c0aee9589c0bb3d23b1c1393bea99dba36b74ca57cf62bb0dcb46295cc5f
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:b42d5883071226a43f57cb4bb35f68146cb3516f5d4c70364b659492a6f36865
-- Every delete from block_refs owes refs_forms_owed (20261117025900) each document whose block
-- edges it deleted, as 20261117025906 owes each source a delete from refs touches. A build that
-- predates the forms that migration names re-indexes a document's blocks with the grammar it knows
-- and deletes the block edges of those forms, and such a re-index need write no version
-- (20261117025904) and delete no refs row (20261117025906): its block-index pass re-indexes a
-- document no write changed, and a text that names one issue twice, as a bare key in one block and
-- as a tab address in another (`CORE-1` ... `dispatch://CORE-1/plan`), keeps its refs edge, which
-- the bare key still finds, while the block holding the tab address loses its own.
-- This build re-indexes a document's blocks only beside its references, and settles the row after
-- both deletes, in the same transaction (refs.replaceRefs, after refs.IndexBlocks), so only a
-- delete by a build that does not settle this table stays owed.
--
-- A statement trigger over the deleted rows, whose insert keeps an owed row's enqueued_at (`do
-- nothing`), for 20261117025906's reasons. A delete that cascades from the document's own delete
-- owes nothing: the document is gone when the statement's trigger runs, and a gone document owes
-- no text.
-- Its own migration, so the transaction holds block_refs' lock alone, for milliseconds (0153's
-- precedent).
--
-- Migrations `20261117025907_block_refs_refs_forms_delete_trigger`,
-- `20261117025908_comment_block_refs_refs_forms_delete_trigger`,
-- `20261117025909_message_block_refs_refs_forms_delete_trigger` and
-- `20261117025910_ask_block_refs_refs_forms_delete_trigger` also owe a source after a delete from
-- its block reference table, through one statement trigger per table.
--
-- A write that leaves blocks for later, such as `rebuild-refs`' per-source pass or a document
-- version with no rendering, does not settle the queue. An older process may index those deferred
-- blocks without these forms. The row stays owed until a build that reads the forms indexes all the
-- text and blocks after its deletes.
--
-- A gone source's re-index settles its queue row after its delete. The `rebuild-refs` orphan sweep
-- deletes every gone source's edges and then its queue row in one transaction.
-- `refs.ForgetDocument` settles the document after its own delete.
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

create or replace function refs_forms_owe_deleted_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'artifact', gone.artifact_id from gone
  where exists (select 1 from artifacts a where a.id = gone.artifact_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger block_refs_refs_forms_owed_delete after delete on block_refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted_block_refs();
