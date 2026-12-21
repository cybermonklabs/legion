-- 20261217063003_rls_key_priority_members.up.sql — the foreign key that holds priority_members'
-- project_key to its member issue's.
--
-- priority_members already stores project_key, which its recompute and its fields fill set to the
-- member issue's project (20261206010100_priority_members_fields.up.sql), so the table takes no new
-- column and no trigger. The foreign key (issue_key, project_key) to issues (key, project_key), added
-- not valid, holds every later insert and update that sets project_key to its issue's key, and a row
-- whose project_key is still null passes it, as a foreign key passes a null column. A row is derived
-- for one issue, so a deleted issue takes its rows (on delete cascade) rather than refuse the
-- delete before the deferred recompute runs. Flip slice 2 validates it, which reads every stored
-- row, and sets the column not null. An inherited priority stays visible on its member's row.
--
-- A catalog change alone: the not valid foreign key takes SHARE ROW EXCLUSIVE on this table and on
-- issues and reads no row. It rewrites and refuses no row, and the release before writes the issue's
-- own project, which the key admits. Rollback is an image rollback, and the key stays.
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
alter table public.priority_members add constraint priority_members_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
