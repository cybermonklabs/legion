-- 20261218184332_rls_key_artifacts.up.sql — artifacts' key: subject_project, or owner and parties
-- for a document of no project.
--
-- An issue's or a project's document takes its project_key as its subject_project; a conversation
-- file takes its session's project, else owner session:<id> and parties that session and any
-- explicit parties stored on the file (dispatch_keys_of_artifact, 20261218184331). The key trigger
-- artifacts_keys sets them on each insert, and on an update of session_id, issue_key or
-- project_key, so every row written from this migration on, by this release or the one before, is
-- keyed by its own insert; store.FillKeys keys the rows stored before it. project_key,
-- artifacts_one_owner and artifacts_ref_key stay as they are: subject_project is a column no
-- address and no reader of main reads, and the fill's update of it fires neither artifacts_ref_key,
-- whose column list it is not in, nor any check. The check num_nonnulls(subject_project, owner) = 1
-- lands in flip slice 4, after its guard reads the fill done.
--
-- The foreign key (issue_key, project_key) to issues (key, project_key), added not valid, holds
-- every later insert and update of an issue's document to its issue's project; a project's document
-- and a conversation file hold a null issue_key, which the key does not check. It cascades an issue
-- moved to another project to its documents, whose key trigger then keys them by the new project and
-- whose rows artifacts_rekey_children re-keys; flip slice 4 validates it.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on artifacts, and the trigger and the not valid foreign key take SHARE ROW
-- EXCLUSIVE, the key on issues too, and read no row. It rewrites and refuses no row. The release
-- before neither reads nor writes the columns; rollback is an image rollback, and the columns, the
-- trigger and the key stay.
-- It sets its own lock_timeout of 500 ms, then locks issues SHARE ROW EXCLUSIVE, both before it
-- takes artifacts' own lock. Requests take issues and artifacts in both orders (an issue create
-- writes the issue and then its spec; an upload writes the document and then its event updates the
-- issue), so no order rules out a cycle with the migration. Locking issues first means it never
-- waits for issues while it holds artifacts, and the timeout, shorter than Postgres's 1 s
-- deadlock_timeout, makes it the side that gives up in any cycle (55P03, nothing applied): the
-- request goes on, and the runner tries the migration again within its retry budget, as 0066 does
-- (cmd/dispatch/README.md, "Database migrations"). It holds up issue writes for at most 500 ms a
-- wait. store.readKeyMigration holds every key migration that adds a foreign key to that shape.
set local lock_timeout = '500ms';
lock table public.issues in share row exclusive mode;
alter table public.artifacts add column subject_project text;
alter table public.artifacts add column owner text;
alter table public.artifacts add column parties text[];
create trigger artifacts_keys before insert or update of session_id, issue_key, project_key on public.artifacts
	for each row execute function public.dispatch_keys_of_artifact();
alter table public.artifacts add constraint artifacts_issue_project_fkey
	foreign key (issue_key, project_key) references public.issues (key, project_key) on update cascade not valid;
