-- 20261217062956_rls_key_issue_external_links.up.sql — issue_external_links' key: project_key, its
-- issue's project.
--
-- The key trigger issue_external_links_keys sets it on each insert, and on an update of issue_key,
-- from the issue issue_key names (dispatch_keys_from_issue, 20261217062945), so every row written
-- from this migration on, by this release or the one before, is keyed by its own insert;
-- store.FillKeys keys the rows stored before it. The foreign key (issue_key, project_key) to issues
-- (key, project_key), added not valid and cascading a delete as the table's foreign key to issues
-- does, holds every later insert and update to its issue's key; flip slice 2 validates it and adds
-- the check. The table's update trigger check_states_owe_external_link_update fires only where url
-- or issue_key moved (20261206090021), so the fill's update of the key alone marks nothing owed.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger and the not valid foreign key take SHARE ROW
-- EXCLUSIVE, the key on issues too, and read no row. It rewrites and refuses no row. The release
-- before neither reads nor writes the column; rollback is an image rollback, and the column, the
-- trigger and the key stay.
-- It sets its own lock_timeout of 500 ms, then locks issues SHARE ROW EXCLUSIVE, both before it
-- takes this table's own lock. Requests take issues and this table in both orders (an issue
-- create writes the issue and then its children; a handoff inserts its row and then its event
-- updates the issue), so no order rules out a cycle with the migration. Locking issues first means
-- it never waits for issues while it holds this table, and the timeout, shorter than Postgres's
-- 1 s deadlock_timeout, makes it the side that gives up in any cycle (55P03, nothing applied):
-- the request goes on, and the runner tries the migration again within its retry budget, as 0066
-- does (cmd/dispatch/README.md, "Database migrations"). It holds up issue writes for at most
-- 500 ms a wait. store.readKeyMigration holds every key migration that adds a foreign key to that
-- shape.
set local lock_timeout = '500ms';
lock table public.issues in share row exclusive mode;
alter table public.issue_external_links add column project_key text;
create trigger issue_external_links_keys before insert or update of issue_key on public.issue_external_links
	for each row execute function public.dispatch_keys_from_issue('issue_key');
alter table public.issue_external_links add constraint issue_external_links_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
