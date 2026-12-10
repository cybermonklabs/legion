-- 20261201042900_row_security_spec_sources.up.sql — row security on spec_sources, which the merge
-- of main brought (class P, store.RowSecurityProject).
--
-- Class P: spec_sources (20261130044848) holds the repositories whose approved spec a project
-- holds, keyed by project_key and read only by the project's spec-source routes. It takes the
-- same project rule 20261128165632_row_security_architecture_sources gives architecture_sources: the key is
-- one the viewer sees (read once per statement), else dispatch_sees_project, which probes projects
-- as its owner, so the policy never reads projects under row security.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the project rule. Only dispatch_app meets the predicate. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The policy names no role, so it is made before
-- dispatch_app exists (the last migration of this release makes it). store.RowSecurityClasses
-- names the table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to
-- the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on spec_sources for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the census
-- answers 0. Rollback is an image rollback: the release before this one runs as the owner and
-- meets no policy.

alter table public.spec_sources enable row level security;
create policy viewer on public.spec_sources for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (spec_sources.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(spec_sources.project_key)))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (spec_sources.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(spec_sources.project_key)));
