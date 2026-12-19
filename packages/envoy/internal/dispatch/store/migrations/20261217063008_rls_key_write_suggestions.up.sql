-- 20261217063008_rls_key_write_suggestions.up.sql — write_suggestions' keys: project_key, the
-- source's project, and target_project_key, the suggested item's.
--
-- The key trigger write_suggestions_keys sets both on each insert, and on an update of a source or
-- suggested column (dispatch_keys_of_write_suggestion, 20261217062945): project_key from the source
-- issue, else the source document, else the source ask; target_project_key from the suggested item
-- by its kind and id (dispatch_project_of_item), a project-level item's own project included, and
-- null for an item that holds no project. So every suggestion written from this migration on, by
-- this release or the one before, is keyed by its own insert; store.FillKeys keys the suggestions
-- stored before it. The trigger alone holds the keys, since a source and a target each have several
-- kinds of parent.
--
-- Catalog changes alone: neither column has a default, so each add writes one pg_attribute row
-- under a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no
-- row. It rewrites and refuses no row. The release before neither reads nor writes the columns;
-- rollback is an image rollback, and the columns and the trigger stay.
alter table public.write_suggestions add column project_key text;
alter table public.write_suggestions add column target_project_key text;
create trigger write_suggestions_keys before insert or update of source_issue_key, source_artifact_id, source_ask_id, suggested_kind, suggested_id on public.write_suggestions
	for each row execute function public.dispatch_keys_of_write_suggestion();
