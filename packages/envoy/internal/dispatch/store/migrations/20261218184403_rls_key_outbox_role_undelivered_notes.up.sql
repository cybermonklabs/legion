-- 20261218184403_rls_key_outbox_role_undelivered_notes.up.sql — outbox_role_undelivered_notes' key:
-- project_key, the project of the issue the note is posted on.
--
-- The key trigger outbox_role_undelivered_notes_keys sets it on each insert, and on an update of
-- issue_key, from the issue issue_key names (dispatch_keys_from_issue, 20261217062945), so every
-- note the outbox writes from this migration on, in this release or the one before, is keyed by its
-- own insert; store.FillKeys keys the notes stored before it. The trigger alone holds it: main gives
-- the table no foreign key to issues, and an issue's move re-keys it (20261218184406).
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.outbox_role_undelivered_notes add column project_key text;
create trigger outbox_role_undelivered_notes_keys before insert or update of issue_key on public.outbox_role_undelivered_notes
	for each row execute function public.dispatch_keys_from_issue('issue_key');
