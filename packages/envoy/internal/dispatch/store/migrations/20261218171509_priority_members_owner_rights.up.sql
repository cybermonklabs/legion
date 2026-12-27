-- 20261218171509_priority_members_owner_rights.up.sql — the owner's rights of every function that
-- keeps `priority_members` (20261203101732): each function a trigger of the table runs, and each
-- function it calls.
--
-- Each of them runs as its owner, with its search_path pinned to pg_catalog, public, pg_temp. A
-- writer whose session's row security shows it some projects alone then still reads every issue
-- and tuple the membership is computed from and writes every row of it, and no setting of the
-- writer's session changes what a name in a body names. pg_temp comes last because a path that
-- leaves it out has PostgreSQL search the caller's temporary schema first for table and type
-- names: a caller's pg_temp.text domain, whose check calls a function of the caller's, would then
-- run that function as the owner wherever a body declares a text variable. `alter function` leaves
-- each body as it stands, and each body names every table with its schema already.
-- `events_session_title` and `issue_resolved_recompute` take the table's lock and keep other
-- tables, and stay as they are.
--
-- Each of them also loses PUBLIC's EXECUTE, which `create function` grants: a function that runs
-- as its owner and that any role may call runs the owner's rights for that role. A trigger runs
-- its function whatever the writing role's EXECUTE, and a function that runs as its owner calls the
-- others with the owner's EXECUTE. Four callers name one of them as the writing role: the fills
-- (store/cursor_fill.go, store/priority_members_fill.go) call `priority_members_lock` and
-- `priority_members_recompute`, `issue_resolved_recompute` calls `priority_members_lock`, and
-- `events_session_title`, the trigger on events, calls `priority_members_lock_shared`. Each process
-- of this release connects as the owner, which keeps its own EXECUTE, so each of those calls works
-- as before; a role that is not the owner needs EXECUTE on those three functions.
-- TestThePriorityMembersKeepingFunctionsRunAsTheirOwner in internal/dispatch/api holds each of them
-- to its owner's rights, its search_path and no EXECUTE for PUBLIC, and holds that no statement of
-- the priorities read names a function that runs as its owner.
--
-- Each row of priority_members carries its member issue's project (project_key). Every process
-- reads as the table's owner today, so each reader reads every stored row; once row security
-- filters the table on project_key, a reader reads the rows of the projects it may read, and a
-- member issue that inherits a priority through an issue of a project that reader may not read
-- stays counted for it (TestThePriorityMembersCarryTheirMemberIssuesProject).
--
-- The release before sends no statement that names these rights, and its writes fire the same
-- triggers, so it serves beside them; a rollback to it leaves them.
--
-- Locks: `alter function` and `revoke` write pg_proc alone and lock no table.
alter function public.priority_members_recompute(text[], text, boolean) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.priority_members_lock() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.priority_members_lock_shared() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.priority_members_trigger_lock(text, boolean) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.priority_members_mark_exclusive() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_recompute() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.priority_tuples_priority_members_recompute() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_delete() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_fields() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_pair() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.issues_priority_members_rank() security definer set search_path = pg_catalog, public, pg_temp;

revoke execute on function public.priority_members_recompute(text[], text, boolean) from public;
revoke execute on function public.priority_members_lock() from public;
revoke execute on function public.priority_members_lock_shared() from public;
revoke execute on function public.priority_members_trigger_lock(text, boolean) from public;
revoke execute on function public.priority_members_mark_exclusive() from public;
revoke execute on function public.issues_priority_members_recompute() from public;
revoke execute on function public.priority_tuples_priority_members_recompute() from public;
revoke execute on function public.issues_priority_members_delete() from public;
revoke execute on function public.issues_priority_members_fields() from public;
revoke execute on function public.issues_priority_members_pair() from public;
revoke execute on function public.issues_priority_members_rank() from public;
