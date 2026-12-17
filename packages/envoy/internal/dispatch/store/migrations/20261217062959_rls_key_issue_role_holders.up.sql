-- 20261217062959_rls_key_issue_role_holders.up.sql — issue_role_holders' key: project_key, its
-- issue's project.
--
-- The key trigger issue_role_holders_keys sets it on each insert, and on an update of issue_key,
-- from the issue issue_key names (dispatch_keys_from_issue, 20261217062945), so every row written
-- from this migration on, by this release or the one before, is keyed by its own insert;
-- store.FillKeys keys the rows stored before it. The foreign key (issue_key, project_key) to issues
-- (key, project_key), added not valid and cascading a delete as the table's foreign key to issues
-- does, holds every later insert and update to its issue's key; flip slice 2 validates it and adds
-- the check. The table's trigger role_holders_mirror mirrors every update into
-- issue_role_session_holders; 20261217063009 keeps it from firing on an update of the key alone.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger and the not valid foreign key take SHARE ROW
-- EXCLUSIVE, the key on issues too, and read no row. It rewrites and refuses no row. The release
-- before neither reads nor writes the column; rollback is an image rollback, and the column, the
-- trigger and the key stay.
alter table public.issue_role_holders add column project_key text;
create trigger issue_role_holders_keys before insert or update of issue_key on public.issue_role_holders
	for each row execute function public.dispatch_keys_from_issue('issue_key');
alter table public.issue_role_holders add constraint issue_role_holders_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
