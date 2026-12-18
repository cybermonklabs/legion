-- 20261217062958_rls_key_issue_resolved.up.sql — issue_resolved's key: project_key, its issue's
-- project.
--
-- The key trigger issue_resolved_keys sets it on each insert, and on an update of issue_key, from
-- the issue issue_key names (dispatch_keys_from_issue, 20261217062945), so every row the recompute
-- writes from this migration on, in this release or the one before, is keyed by its own insert;
-- store.FillKeys keys the rows stored before it. The foreign key (issue_key, project_key) to issues
-- (key, project_key), added not valid and cascading a delete as the table's foreign key to issues
-- does, holds every later insert and update to its issue's key; flip slice 2 validates it and adds
-- the check. An inherited priority stays visible on its issue's row: the row is that issue's.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger and the not valid foreign key take SHARE ROW
-- EXCLUSIVE, the key on issues too, and read no row. It rewrites and refuses no row. The release
-- before neither reads nor writes the column; rollback is an image rollback, and the column, the
-- trigger and the key stay.
-- It locks issues SHARE ROW EXCLUSIVE in its first statement, before it takes this table's ACCESS
-- EXCLUSIVE, so it never waits for issues while it holds this table: the migration and a request
-- that holds an issue's row and goes on to write this table cannot close the cycle 0064 to 0066
-- closed (cmd/dispatch/README.md, "Database migrations"). The runner's first lock holds issues at
-- SHARE UPDATE EXCLUSIVE already, which no read or write of a row waits on, and
-- pgmigrate.LockTimeout bounds this wait, which is tried again within the run's retry budget.
-- store.readKeyMigration holds every key migration that adds a foreign key to that order.
lock table public.issues in share row exclusive mode;
alter table public.issue_resolved add column project_key text;
create trigger issue_resolved_keys before insert or update of issue_key on public.issue_resolved
	for each row execute function public.dispatch_keys_from_issue('issue_key');
alter table public.issue_resolved add constraint issue_resolved_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
