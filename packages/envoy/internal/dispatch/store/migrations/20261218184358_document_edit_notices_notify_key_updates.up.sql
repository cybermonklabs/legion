-- 20261218184358_document_edit_notices_notify_key_updates.up.sql — document_edit_notices_notify
-- ignores an update of document_edit_notices that changes its key alone.
--
-- document_edit_notices_notify fires after every insert and update of a row with a due time and
-- notifies dispatch_edit_notices, which wakes the edit notice sweep in every process (0157).
-- store.FillKeys keys the rows stored before 20261218184350 with an update that writes project_key,
-- owner and parties alone, and that update would wake every sweep for each row it keys. So the
-- update arm becomes a trigger of its own whose WHEN skips an update that changes the key columns
-- and nothing else: it fires where the key is as it was, as it fired before on every update, a
-- no-op update included, or where any column the release before writes moved. Inserts fire as
-- they did. The change lives in the database, so the release before, which still serves beside
-- this one in a roll, shares it.
--
-- Both statements are in this one transaction, so no update falls between the two triggers. Each
-- takes SHARE ROW EXCLUSIVE on document_edit_notices, which holds off its writes and no read, for
-- the catalog write alone, and reads no row. It rewrites and refuses no row. Rollback is an image
-- rollback, and the triggers stay.
create or replace trigger document_edit_notices_notify after insert on public.document_edit_notices
	for each row when (new.due_at is not null)
	execute function public.document_edit_notices_notify();
create trigger document_edit_notices_notify_update after update on public.document_edit_notices
	for each row when (new.due_at is not null
		and ((old.project_key, old.owner, old.parties) is not distinct from (new.project_key, new.owner, new.parties)
			or (old.artifact_id, old.from_version, old.to_version, old.editors, old.last_editor, old.due_at)
				is distinct from (new.artifact_id, new.from_version, new.to_version, new.editors, new.last_editor, new.due_at)))
	execute function public.document_edit_notices_notify();
