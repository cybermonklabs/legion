-- 20261219002210_artifacts_reread_block_ref_targets.up.sql — the target key of a block reference
-- that names a document, or a block of one, follows the document's address: its creation after the
-- reference, its rename and its removal.
--
-- block_refs.target_project_key is the project dispatch_project_of_item answers for the item a
-- reference names, read when the reference's key trigger fires (20261218184331). A document is
-- named by its address (ref_key) or its id, and a block by `<address>#<block>`; text.TargetID reads
-- them from the citation's text alone, so refs stores a citation of PUB/later-md before that
-- document is written, with a null target. The target goes stale three ways: the document is
-- written after the citation, renamed (its ref_key moves, and the citation keeps the old address),
-- or removed. The key census compares each reference's target with what dispatch_project_of_item
-- answers now, so a stale target would read as unkeyed for ever and the fill cannot mend it.
--
-- dispatch_reread_document_citations(address, id) writes the target again, as
-- dispatch_project_of_item answers it now, on every reference that names the document by address
-- or id (block_refs_to) or a block of it (block_refs_to_document, 20261219002209) and holds another
-- target, and on every write suggestion that names the document by address or id
-- (write_suggestions' target_project_key, slice 2k's, which its census compares with
-- dispatch_project_of_item and nothing else re-reads; write_suggestions_suggested, 20261219002216).
-- artifacts_reread_citations_written calls it after each insert and delete of a document, and
-- artifacts_reread_citations_renamed after an update that moves its ref_key, for the old address
-- and the new. Each first takes the name lock exclusive (dispatch_lock_item_names, 20261218184331)
-- on document:<address> and document:<id>, the old address and the new for a rename, which every
-- citation's key trigger takes shared, by dispatch_item_name, before it reads its target: a
-- citation of the document, or of a block of it, written beside the write either commits first,
-- and the re-read sees it, or waits and reads the target after it.
-- dispatch_rekey_session_documents (20261219002211) calls the re-read for each conversation file
-- of a session placed in a project, whose files' project dispatch_project_of_item reads through
-- the session; a citation beside the placement meets it at the session's key lock instead. A move
-- of the document's issue is re-read by issues_rekey_block_ref_targets (20261218184401).
--
-- The functions run as their owner (security definer, search_path pinned), so they re-key rows the
-- writer's policy would not show, and EXECUTE is revoked from PUBLIC and granted to dispatch_app
-- (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin). Each update writes target_project_key alone,
-- which no key trigger (block_refs' `update of artifact_id, to_kind, to_id`, write_suggestions'
-- `update of source_issue_key, source_artifact_id, source_ask_id, suggested_kind, suggested_id`)
-- and no audited trigger acts on.
--
-- This makes two functions and two triggers. Each trigger takes SHARE ROW EXCLUSIVE on
-- artifacts, which holds off writes of a document and no read, for the catalog write alone, and
-- reads no row. It rewrites and refuses no row; a document the release before writes, renames or
-- removes re-reads the references that name it. Rollback is an image rollback; the triggers stay.
create function public.dispatch_reread_document_citations(address text, document uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.to_kind in ('artifact', 'document') and b.to_id in (address, document::text)
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
  update public.block_refs b set target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)
  where b.to_kind in ('block', 'document_block') and split_part(b.to_id, '#', 1) = address
    and b.target_project_key is distinct from public.dispatch_project_of_item(b.to_kind, b.to_id);
  update public.write_suggestions w set target_project_key = public.dispatch_project_of_item(w.suggested_kind, w.suggested_id)
  where w.suggested_kind in ('artifact', 'document') and w.suggested_id in (address, document::text)
    and w.target_project_key is distinct from public.dispatch_project_of_item(w.suggested_kind, w.suggested_id);
end $$;
revoke execute on function public.dispatch_reread_document_citations(text, uuid) from public;
grant execute on function public.dispatch_reread_document_citations(text, uuid) to dispatch_app;

create function public.dispatch_reread_artifact_citations() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if tg_op = 'INSERT' then
    perform public.dispatch_lock_item_names(array['document', 'document'], array[new.ref_key, new.id::text]);
  elsif tg_op = 'DELETE' then
    perform public.dispatch_lock_item_names(array['document', 'document'], array[old.ref_key, old.id::text]);
  else
    perform public.dispatch_lock_item_names(array['document', 'document', 'document'],
      array[old.ref_key, new.ref_key, new.id::text]);
  end if;
  if tg_op in ('UPDATE', 'DELETE') then
    perform public.dispatch_reread_document_citations(old.ref_key, old.id);
  end if;
  if tg_op in ('UPDATE', 'INSERT') then
    perform public.dispatch_reread_document_citations(new.ref_key, new.id);
  end if;
  return null;
end $$;
revoke execute on function public.dispatch_reread_artifact_citations() from public;
grant execute on function public.dispatch_reread_artifact_citations() to dispatch_app;

create trigger artifacts_reread_citations_written after insert or delete on public.artifacts
	for each row execute function public.dispatch_reread_artifact_citations();
create trigger artifacts_reread_citations_renamed after update on public.artifacts
	for each row when (old.ref_key is distinct from new.ref_key)
	execute function public.dispatch_reread_artifact_citations();
