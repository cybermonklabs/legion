-- 20261218184359_document_search_items_queue_key_updates.up.sql — document_search_items_queue
-- ignores an update of document_search that changes its key alone.
--
-- document_search_items_queue fires after every insert, update and delete of document_search and
-- queues the document's search item (20261201082432). store.FillKeys keys the rows stored before
-- 20261218184352 with an update that writes project_key, owner and parties alone, and that update
-- would queue a search item for every document it keys. So the update arm becomes a trigger of its
-- own whose WHEN skips an update that changes the key columns and nothing else: it fires where the
-- key is as it was, as it fired before on every update, a no-op update included, or where any
-- column the release before writes moved. Inserts and deletes fire as they did. The change lives
-- in the database, so the release before, which still serves beside this one in a roll, shares it.
--
-- Both statements are in this one transaction, so no update falls between the two triggers. Each
-- takes SHARE ROW EXCLUSIVE on document_search, which holds off its writes and no read, for the
-- catalog write alone, and reads no row. It rewrites and refuses no row. Rollback is an image
-- rollback, and the triggers stay.
create or replace trigger document_search_items_queue after insert or delete on public.document_search
	for each row execute function public.document_search_items_queue();
create trigger document_search_items_queue_update after update on public.document_search
	for each row when ((old.project_key, old.owner, old.parties) is not distinct from (new.project_key, new.owner, new.parties)
		or (old.artifact_id, old.number, old.created_at, old.search)
			is distinct from (new.artifact_id, new.number, new.created_at, new.search))
	execute function public.document_search_items_queue();
