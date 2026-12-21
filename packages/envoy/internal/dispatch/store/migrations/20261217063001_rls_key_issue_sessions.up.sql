-- 20261217063001_rls_key_issue_sessions.up.sql — issue_sessions' key: project_key, its issue's
-- project.
--
-- The key trigger issue_sessions_keys sets it on each insert, and on an update of issue_key, from
-- the issue issue_key names (dispatch_keys_from_issue, 20261217062945), so every row written from
-- this migration on, by this release, the one before or the events trigger that records a session's
-- write, is keyed by its own insert; store.FillKeys keys the rows stored before it, the largest table
-- of slice 2k's fills. The trigger alone holds it: main gives the table no foreign key to issues, so
-- a row may outlive its issue, and a key that names no issue stays null.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row.
-- It rewrites and refuses no row. The release before neither reads nor writes the column; rollback
-- is an image rollback, and the column and the trigger stay.
alter table public.issue_sessions add column project_key text;
create trigger issue_sessions_keys before insert or update of issue_key on public.issue_sessions
	for each row execute function public.dispatch_keys_from_issue('issue_key');
