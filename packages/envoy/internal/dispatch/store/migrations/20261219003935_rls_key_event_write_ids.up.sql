-- 20261219003935_rls_key_event_write_ids.up.sql — event_write_ids' key: project_key, the project of
-- the issue the row names.
--
-- main gives the table no foreign key to issues of its own, the event it names referencing the issue
-- already, and so the foreign key this adds cascades no delete; flip slice 3 validates it.
--
-- Catalog changes alone: the column has no default, so adding it writes one pg_attribute row under
-- a brief ACCESS EXCLUSIVE on the table, and the trigger and the not valid foreign key take SHARE ROW
-- EXCLUSIVE, the key on issues too, and read no row. It rewrites and refuses no row. The release
-- before neither reads nor writes the column; rollback is an image rollback, and the column, the
-- trigger and the key stay.
-- It sets its own lock_timeout of 500 ms, then locks issues SHARE ROW EXCLUSIVE, both before it
-- takes this table's own lock, as every key migration that adds a foreign key to issues does
-- (store.readKeyMigration; cmd/dispatch/README.md, "The key census"): requests take issues and its
-- children in both orders, and the timeout, shorter than Postgres's 1 s deadlock_timeout, makes the
-- migration the side that gives up in any cycle (55P03, nothing applied), which the runner tries
-- again within its retry budget.
set local lock_timeout = '500ms';
lock table public.issues in share row exclusive mode;
alter table public.event_write_ids add column project_key text;
create trigger event_write_ids_keys before insert or update of issue_key on public.event_write_ids
	for each row execute function public.dispatch_keys_from_issue('issue_key');
alter table public.event_write_ids add constraint event_write_ids_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on update cascade not valid;
