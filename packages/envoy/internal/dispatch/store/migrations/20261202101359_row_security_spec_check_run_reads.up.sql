-- 20261202101359_row_security_spec_check_run_reads.up.sql — row security on spec_check_run_reads
-- (class P, store.RowSecurityProject).
--
-- Class P: spec_check_run_reads (20261201131239) holds one row per attempt of a CI-results run
-- Dispatch read, keyed by (repository, run_id, attempt), with the run's project in project_key.
-- specresults.ReadOf (internal/dispatch/specresults/reads.go) reads it before a read of GitHub,
-- and specresults.RecordRead and specresults.RefuseRead insert its row first in the transaction of
-- the read, which writes the read's spec_check_results where it records them; the boot's
-- repository-rename pass (store.RewriteRenamedRepositories) rewrites its repository on the system
-- pool. It takes the project policy 20261128165642_row_security_spec_check_results gives
-- spec_check_results: the key is one the viewer sees (read once per statement), else
-- dispatch_sees_project, which probes projects as its owner, so the policy never reads projects
-- under row security.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the
-- fast path), or the project rule. Only dispatch_app meets the third arm. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The policy names no role, so it is made before
-- dispatch_app exists (20261210181340_dispatch_app_role makes it after every row-security
-- migration, and its grant covers the tables made earlier). store.RowSecurityClasses names the
-- table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the
-- catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on spec_check_run_reads for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and reads no row, so the census admits the migration at
-- any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the
-- census answers 0. Rollback is an image rollback: the release before this one runs as the owner
-- and meets no policy.

alter table public.spec_check_run_reads enable row level security;
create policy viewer on public.spec_check_run_reads for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (spec_check_run_reads.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(spec_check_run_reads.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (spec_check_run_reads.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(spec_check_run_reads.project_key)));
