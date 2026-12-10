-- 20261202101401_row_security_issue_filings.up.sql — row security on issue_filings, the issues
-- Legion sessions filed (class P of plan D4).
--
-- Class P: issue_filings (20261117100007) holds each issue filed by a Legion session of
-- project_key, written by legionfacts.Run on the system pool. It takes the project policy
-- 20261201042900_row_security_spec_sources gives spec_sources and
-- 20261202081226_row_security_project_controllers gives project_controllers: the key is one the
-- viewer sees (read once per statement), else dispatch_sees_project, which probes projects as its
-- owner, so the policy never reads projects under row security.
--
-- The other three tables of the Legion facts consumer are class N (machinery holding no content
-- of a project, no policy and row security off): issue_facts_cursor (feed cursors with no project
-- column; legionfacts.CursorAge reads min(updated_at) under the request role), issue_facts_computed
-- (per-project whole-read bookkeeping read and written only on the system pool), and
-- delivery_changes_pending (the change log's outbox queue written by triggers through
-- delivery_change_log_pending and drained into delivery_changes on the system pool through
-- delivery_changes_drain).
--
-- issue_filings gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose first two arms are the same: the statement does not run as the request role
-- (dispatch_request_role), or the viewer is open while no project is private (the R5 fast path).
-- Only dispatch_app meets the third arm. The table's owner bypasses row security, which is not
-- forced, so the migrations, the system pool, legionfacts.Run and the release before this one read
-- and write every row as before, and every other role (the read login) passes the first arm. The
-- policy names no role, so it is made before dispatch_app exists (20261209203104_dispatch_app_role
-- makes it, and its grant covers the table, made earlier). store.RowSecurityClasses names the
-- table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the
-- catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on issue_filings for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of these
-- migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10): the
-- migration holds no table while it waits for another, so no request can close a lock cycle with
-- it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

alter table public.issue_filings enable row level security;
create policy viewer on public.issue_filings for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_filings.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_filings.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_filings.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_filings.project_key)));
