-- 20261117025907_block_refs_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:ff66c0aee9589c0bb3d23b1c1393bea99dba36b74ca57cf62bb0dcb46295cc5f
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:b42d5883071226a43f57cb4bb35f68146cb3516f5d4c70364b659492a6f36865
-- Every delete from block_refs owes refs_forms_owed (20261117025900) each document that still
-- stands whose block edges it deleted, as 20261117025906 owes each source a delete from refs
-- touches; a delete that cascades from the document's own delete owes nothing. A build that
-- predates the forms that migration names re-indexes a document's blocks with the grammar it knows
-- and deletes the block edges of those forms, and such a re-index need write no version
-- (20261117025904) and delete no refs row (20261117025906): its block-index pass re-indexes a
-- document no write changed, and a text that names one issue twice, as a bare key in one block and
-- as a tab address in another (`CORE-1` ... `dispatch://CORE-1/plan`), keeps its refs edge, which
-- the bare key still finds, while the block holding the tab address loses its own.
-- This build re-indexes a document's blocks only beside its references, and settles the row after
-- both deletes, in the same transaction (docs' indexRenderedVersion: the block index, then the
-- reconciliation of the references with refs.Replacement.SettlingForms), so only a delete by a
-- build that does not settle this table stays owed.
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
-- A document's removal (`refs.ForgetDocument`) settles the document after its delete from refs,
-- before the document's own row goes.
--
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:63923418ea70d3158df49d1e16475ad3cf400ab16ec69c5871e61eec8e755a50
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:390c6d6b2d56af6399620ac5396cdf6f9f1aec511e766be131e08000a25206cd
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:00939c278b8aba5648e97fce0a02173a0c38badb50d9cb1526b7258dd1e29443
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:041a40c4d142bbd3ffe47734ecb6a8309dfeb7d712c637c174bb7e50c2e331dc
-- Each migration touches no stored row. The server drains the queue in
-- `docs.Service.RunRefsFormsReconciliation`, under `docs.RefsFormsLease` in
-- `internal/dispatch/docs/refs_forms.go`. Edges for these forms in text stored before the release
-- or rewritten by the preceding release appear with no edit or command run.
-- Ask-specific settlement ordering is in
-- `20261117025910_ask_block_refs_refs_forms_delete_trigger.up.sql`.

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
