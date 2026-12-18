-- 20261218184405_rls_key_project_access_changes.up.sql — project_access_changes' key: project_key,
-- the project of its event, a project.access_changed.
--
-- The key trigger project_access_changes_keys sets it on each insert, and on an update of event_id,
-- from the subject of the event event_id names (dispatch_keys_from_event, 20261218184400), so every
-- change access.recordProjectChanges records from this migration on, in this release or the one
-- before, is keyed by its own insert; store.FillKeys keys the rows stored before it. The trigger
-- takes no argument, so it leaves the table's own owner column, the project owner's login, as the
-- writer wrote it. The trigger alone holds the key: a foreign key to its event's subject would need
-- a unique index on events (id, subject_project), a second index over every event for one small
-- table.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.project_access_changes add column project_key text;
create trigger project_access_changes_keys before insert or update of event_id on public.project_access_changes
	for each row execute function public.dispatch_keys_from_event();
