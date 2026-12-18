-- 20261217062947_rls_key_check_results.up.sql — check_results' keys: project_key, its issue's
-- project, and target_project_key, the project of the issue whose Verification it checks.
--
-- The key trigger check_results_keys sets both on each insert, and on an update of issue_key or
-- check_issue_key, from the issues those columns name (dispatch_keys_from_issue, 20261217062945).
-- store.FillKeys keys the rows stored before this migration. The foreign keys (issue_key,
-- project_key) and (check_issue_key, target_project_key) to issues (key, project_key), added not
-- valid and cascading a delete as check_results' foreign keys to issues do, hold every later insert
-- and update to the issues' own keys; flip slice 2 validates them and adds the checks.
--
-- Catalog changes alone: neither column has a default, so each add writes one pg_attribute row
-- under a brief ACCESS EXCLUSIVE on the table, and the trigger and the not valid foreign keys take
-- SHARE ROW EXCLUSIVE, the keys on issues too, and read no row. It rewrites and refuses no row. The
-- release before neither reads nor writes the columns; rollback is an image rollback, and the
-- columns, the trigger and the keys stay.
-- It locks issues SHARE ROW EXCLUSIVE in its first statement, before it takes this table's ACCESS
-- EXCLUSIVE, so it never waits for issues while it holds this table: the migration and a request
-- that holds an issue's row and goes on to write this table cannot close the cycle 0064 to 0066
-- closed (cmd/dispatch/README.md, "Database migrations"). The runner's first lock holds issues at
-- SHARE UPDATE EXCLUSIVE already, which no read or write of a row waits on, and
-- pgmigrate.LockTimeout bounds this wait, which is tried again within the run's retry budget.
-- store.readKeyMigration holds every key migration that adds a foreign key to that order.
lock table public.issues in share row exclusive mode;
alter table public.check_results add column project_key text;
alter table public.check_results add column target_project_key text;
create trigger check_results_keys before insert or update of issue_key, check_issue_key on public.check_results
	for each row execute function public.dispatch_keys_from_issue('issue_key', 'check_issue_key');
alter table public.check_results add constraint check_results_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
alter table public.check_results add constraint check_results_check_issue_project_fkey
	foreign key (check_issue_key, target_project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
