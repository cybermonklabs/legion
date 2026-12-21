-- 20261217062957_rls_key_issue_links.up.sql — issue_links' keys: project_key, its issue's project,
-- and target_project_key, its target's.
--
-- The key trigger issue_links_keys sets both on each insert, and on an update of issue_key or
-- target_key, from the issues those columns name (dispatch_keys_from_issue, 20261217062945), so
-- every link written from this migration on, by this release or the one before, is keyed by its own
-- insert; store.FillKeys keys the links stored before it. The foreign keys (issue_key, project_key)
-- and (target_key, target_project_key) to issues (key, project_key), added not valid and cascading a
-- delete as the table's foreign keys to issues do, hold every later insert and update to the issues'
-- own keys; flip slice 2 validates them and adds the checks. The table's trigger
-- delivery_rank_link_revision returns at once where issue_key, kind and target_key are as they were
-- (20261212070521), so the fill's update of the keys alone advances no revision.
--
-- Catalog changes alone: neither column has a default, so each add writes one pg_attribute row
-- under a brief ACCESS EXCLUSIVE on issue_links, a table long reads hold, which this one-table key
-- migration takes alone (store.TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation);
-- the trigger and the not valid foreign keys take SHARE ROW EXCLUSIVE, the keys on issues too, and
-- read no row. It rewrites and refuses no row. The release before neither reads nor writes the
-- columns; rollback is an image rollback, and the columns, the trigger and the keys stay.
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
alter table public.issue_links add column project_key text;
alter table public.issue_links add column target_project_key text;
create trigger issue_links_keys before insert or update of issue_key, target_key on public.issue_links
	for each row execute function public.dispatch_keys_from_issue('issue_key', 'target_key');
alter table public.issue_links add constraint issue_links_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
alter table public.issue_links add constraint issue_links_target_project_fkey
	foreign key (target_key, target_project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
