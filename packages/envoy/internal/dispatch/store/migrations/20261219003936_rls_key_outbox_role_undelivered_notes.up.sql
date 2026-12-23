-- 20261219003936_rls_key_outbox_role_undelivered_notes.up.sql — outbox_role_undelivered_notes' key:
-- project_key, the project of the issue the note is posted on.
--
-- The trigger alone holds the key: main gives the table no foreign key to issues.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.outbox_role_undelivered_notes add column project_key text;
create trigger outbox_role_undelivered_notes_keys before insert or update of issue_key on public.outbox_role_undelivered_notes
	for each row execute function public.dispatch_keys_from_issue('issue_key');
