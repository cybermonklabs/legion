-- 20261202101400_row_security_legion_facts.up.sql — row security on the tables of #5814's
-- stored per-issue Legion facts and filings: issue_facts (class P) and issue_filings (class P)
-- (plan D4, INFRA-6168).
--
-- Class P: issue_facts (20261117100000) holds each worked issue's stored Legion facts, keyed by
-- (project_key, issue_key), written by legionfacts.Run on the system pool and read by the Legion
-- board (GET /api/v1|v2/projects/{key}/legion/board and deliveryHub's readLegionBoardView) under
-- the reader's viewer. issue_filings (20261117100007) holds each issue filed by a Legion session
-- of project_key, written by legionfacts.Run on the system pool. Each takes the project policy
-- 20261201042900_row_security_spec_sources gives spec_sources and
-- 20261202081226_row_security_controllers_search_records gives project_controllers: the key is
-- one the viewer sees (read once per statement), else dispatch_sees_project, which probes projects
-- as its owner, so neither policy reads projects under row security.
--
-- The other three tables #5814 adds are class N (machinery holding no content of a project, no
-- policy and row security off): issue_facts_cursor (feed cursors with no project column;
-- legionfacts.CursorAge reads min(updated_at) under the request role), issue_facts_computed
-- (per-project whole-read bookkeeping read and written only on the system pool), and
-- delivery_changes_pending (the change log's outbox queue written by triggers through
-- delivery_change_log_pending and drained into delivery_changes on the system pool through
-- delivery_changes_drain).
--
-- Each table below gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose first two arms are the same: the statement does not run as the request role
-- (dispatch_request_role), or the viewer is open while no project is private (the R5 fast path).
-- Only dispatch_app meets the third arm. The tables' owner bypasses row security, which is not
-- forced, so the migrations, the system pool, legionfacts.Run and the release before this one read
-- and write every row as before, and every other role (the read login) passes the first arm. The
-- policies name no role, so they are made before dispatch_app exists
-- (20261202101401_dispatch_app_role, the last migration of this release, makes it, and its grant
-- covers the tables made earlier). store.RowSecurityClasses names each table's class and reason,
-- and store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each alter and policy
-- takes ACCESS EXCLUSIVE on its table for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and reads no row, so the census admits the migration at
-- any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the
-- census answers 0. Rollback is an image rollback: the release before this one runs as the owner
-- and meets no policy.

alter table public.issue_facts enable row level security;
create policy viewer on public.issue_facts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_facts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_facts.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_facts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_facts.project_key)));

alter table public.issue_filings enable row level security;
create policy viewer on public.issue_filings for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_filings.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_filings.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (issue_filings.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(issue_filings.project_key)));
