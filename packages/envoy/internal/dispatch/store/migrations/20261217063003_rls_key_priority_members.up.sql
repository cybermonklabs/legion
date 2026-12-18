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
-- It locks issues SHARE ROW EXCLUSIVE in its first statement, before it takes this table's own
-- SHARE ROW EXCLUSIVE, so it never waits for issues while it holds this table: the migration and a request
-- that holds an issue's row and goes on to write this table cannot close the cycle 0064 to 0066
-- closed (cmd/dispatch/README.md, "Database migrations"). The runner's first lock holds issues at
-- SHARE UPDATE EXCLUSIVE already, which no read or write of a row waits on, and
-- pgmigrate.LockTimeout bounds this wait, which is tried again within the run's retry budget.
-- store.readKeyMigration holds every key migration that adds a foreign key to that order.
lock table public.issues in share row exclusive mode;
alter table public.priority_members add constraint priority_members_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade on update cascade not valid;
