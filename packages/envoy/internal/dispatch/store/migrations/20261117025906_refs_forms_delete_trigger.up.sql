-- 20261117025906_refs_forms_delete_trigger.up.sql
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:d39092aeb5aab1cab0cdb8c07d0ba96b3d8220f4c305657bea339bb08e0ac913
-- Every delete from refs owes refs_forms_owed (20261117025900) each source whose edges it deleted.
-- An older build deletes the edges of the forms that migration names whenever it re-indexes a text
-- with the grammar it knows, and not every such re-index is a write of the source row the four
-- trigger migrations before the seed watch: its drain of a refs_grammar_owed `scope` row re-indexes
-- each comment, ask and issue message of a document's scope that writes a `#id`
-- (refs.ReindexScopeSource), and its block-index pass re-indexes a document this build left owed a
-- block index (docs.Service.indexOwedDocument), each from text no write changed. Each of those
-- re-indexes drops a refs edge of these forms with a delete from refs, so a trigger on it sees them
-- all. Its block re-index drops the edges the blocks hold with a delete of its own, which deletes
-- no refs row where the text still names the target elsewhere; the four migrations after this one
-- owe the same on a delete from each block table (20261117025907-20261117025910).
-- This build settles a source's row once it has indexed the whole text, its blocks too, in the
-- transaction that settles it, after every delete that index made: a write's reconciliation of its
-- references settles after the block re-index the same write queued before it
-- (refs.Replacement.SettlingForms), an ask's parts settle after its question
-- (refs.PlanAskParts; 20261117025910 describes a write of the parts alone), a gone source's
-- re-index (refs.planReindex and refs.reindexPlan.queue) settles after its delete, and
-- rebuild-refs' orphan sweep settles the sources it found gone in the sweep's own transaction
-- (refs.RebuildAll). The forms drain also settles, with no index, the row of a document that is
-- retired or holds no markdown version, which owes no text (docs' drainFormsDocument,
-- refs.SettleOwed). A write that leaves the source's blocks for later - rebuild-refs' re-index of
-- each source, a document version with no rendering - settles nothing of this table, and the
-- source stays owed until this build's own block index of it. So only a delete by a build that
-- does not settle this table, or one this build's whole index has not yet followed, leaves its
-- source owed.
-- A physical document removal settles this table after deleting the document's reference rows and
-- before deleting the document's row (refs.ForgetDocument, which api's removeArtifact calls).
--
-- A statement trigger over the deleted rows rather than a row trigger: a write's re-index deletes
-- its edges in one statement (refs.Replacement.Queue), and the source it owes is the same for
-- every row that statement deletes, so one insert per statement owes it once, where a row trigger
-- would insert once per edge. A statement that deletes no row inserts nothing.
-- The insert keeps an owed row's enqueued_at (`do nothing`): a delete re-reads no text, it only
-- says the text is owed, and each path of this build that deletes holds the lock its source's
-- writers take, the owner lock (store.LockOwner, a transaction advisory lock that replaced the
-- owner row's `for no key update`; a drain takes no source row), so a drain that listed the row
-- earlier either ran after this delete committed and indexes the text as it stands, or ran before
-- it and settled the row, which this insert then writes again.
-- Only the queue's four source kinds are owed, and only an id in the one spelling a source's
-- `id::text` writes, the canonical lowercase uuid (refs.canonicalUUID's rule): a refs row a test
-- writes for a synthetic source carries an id that is no uuid and owes nothing, and the filter
-- reads the id before the cast, so such a row is passed over rather than refused.
-- Its own migration, so the transaction holds refs' lock alone, for milliseconds (0153's
-- precedent).
--
-- The statement trigger calls `refs_forms_owe_deleted`. This migration touches no stored row.
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:ab47fd6045044c969e1b519ce0d1a1a137fe31b9ad5302af1ac54566647d0190
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:80450488d3df474c0c79243070603b5273b54dffde0ae9a5876ceafb78537a81
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:22c4d9d2e911ef6484bdb0ba9504931f8aa95c0395df9cf6fd1d8263d2a2392d
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:c3228fa8c2f995d5380b995133fc8a6213f146c118478c829375886d2ff12aee
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:902332e809c12f6e6ce32866b2c2214a891830a940124420ee532bd9890fbb75
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:c62750366a1d8ba061955400d941734a9fa6a15ad5d0dc933a049bfd07b3e938
create or replace function refs_forms_owe_deleted() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct gone.from_kind, gone.from_id::uuid from gone
  where gone.from_kind in ('comment', 'ask', 'message', 'artifact')
    and gone.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_forms_owed_delete after delete on refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted();
