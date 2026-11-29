-- 20261128230940_row_security_merged_tables.up.sql — row security on the tables the merge of main brought and on the search coverage counts by project (classes C, I and PC of plan D4, plan departure 16, INFRA-6168).
--
-- Class C: comment_thread_follows (20261128175523), a session's choice to follow or leave a comment
-- thread, through the thread's root comment it names, under comments' row security. Class I:
-- search_coverage_issues (20261124011834), an issue's coverage state, through the issue its key
-- names, under issues' row security. Class PC: search_coverage_project_counts and
-- search_coverage_project_deltas (20261128230939), through their own project_key by the project
-- rule (dispatch_sees_project('') is false, so '' takes an arm of its own); a row whose project_key is '' counts items of no project (the windows of a conversation's
-- file or of a message on no issue, a conversation's file's versions) and passes an open viewer
-- alone, never a limited member's credential, which is never open (dispatch_viewer_open). Such a
-- row holds no item of any project, so it shows nothing of a hidden one
-- (dispatch://INFRA-6168/comment/13cf7988-37c2-4a4b-8e81-b56aaf9f6284). main's
-- search_coverage_counts, search_coverage_deltas and search_coverage_filled, and
-- search_coverage_project_filled, the fill's one row with no project, have no policy: the request
-- role holds no privilege on main's three (20261128230941_dispatch_app_role revokes them).
--
-- Each table below gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private
-- (the R5 fast path), or the class's predicate. Only dispatch_app meets the predicate. The table's
-- owner bypasses row security, which is not forced, so the migrations, the system pool, the
-- counting functions that run as their owner and the release before this one, which runs as the
-- owner, read and write every row as before, and every other role (the read login) passes the
-- first arm. The first two arms each read only the settings and are read once per statement. A
-- policy names no role, so it is made before dispatch_app exists (the last migration of this
-- release makes it). store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.
--
-- What it locks. The search coverage tables are written by the counting triggers inside other
-- writes, in both orders: a write of an issue refreshes its state row (search_coverage_issues) and
-- then writes a delta row, and a write of embeddings writes its delta rows and then refreshes the
-- issues it names. So whichever order this takes them in, a writer that holds one and waits for the
-- other can close a cycle with it. The lock_timeout below, 500 ms, is shorter than
-- deadlock_timeout (1 s by default), so the migration gives up first, before either deadlock check
-- runs, having applied nothing, and pgmigrate applies it again, as 20261124011834 says of its own.
-- The fold writes the delta rows and then the base rows, the order this takes them in.
set local lock_timeout = '500ms';

alter table public.comment_thread_follows enable row level security;
create policy viewer on public.comment_thread_follows for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or exists (select 1 from public.comments seen_comment where seen_comment.id = comment_thread_follows.comment_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or exists (select 1 from public.comments seen_comment where seen_comment.id = comment_thread_follows.comment_id));

alter table public.search_coverage_issues enable row level security;
create policy viewer on public.search_coverage_issues for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or exists (select 1 from public.issues seen_issue where seen_issue.key = search_coverage_issues.key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or exists (select 1 from public.issues seen_issue where seen_issue.key = search_coverage_issues.key));

alter table public.search_coverage_project_deltas enable row level security;
create policy viewer on public.search_coverage_project_deltas for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_deltas.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_deltas.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_deltas.project_key)) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_deltas.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_deltas.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_deltas.project_key)) end));

alter table public.search_coverage_project_counts enable row level security;
create policy viewer on public.search_coverage_project_counts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_counts.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_counts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_counts.project_key)) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_counts.project_key = '' then (select dispatch_viewer_open())
			else (search_coverage_project_counts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_counts.project_key)) end));
