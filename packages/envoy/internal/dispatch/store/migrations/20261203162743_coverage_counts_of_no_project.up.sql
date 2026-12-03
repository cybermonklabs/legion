-- 20261203162743_coverage_counts_of_no_project.up.sql — the search coverage counts of no project
-- reach, while a project is private, only a viewer who sees every project of the deployment
-- (INFRA-7328, dispatch://INFRA-7328/comment/3e75ff43-03c0-41bd-9005-d1cc8424adaa, B).
--
-- search_coverage_project_counts and search_coverage_project_deltas (class PC,
-- 20261128230940_row_security_merged_tables) hold a row of project_key '' for the items of no
-- project: a conversation's file and its versions, a message on no issue. Their policies gave that
-- row to every open viewer. A conversation's file is its session's, and a session that acted in a
-- private project is hidden from a viewer who does not see that project (access.SessionClause), so
-- the count of no project told such a viewer how many files a hidden session holds. The rows are
-- counts over every item of no project, which no row can split by session, so the empty key now
-- passes, under the request role, only a viewer who sees every project of the deployment, as a
-- search record that names no project does (20261203144126_search_record_of_no_project). With no
-- project private every open viewer sees every project, and the policy's fast path (an open viewer
-- while no project is private) passes before this arm is read, so nothing changes there.
--
-- dispatch_viewer_sees_every_project is that test: every project of the deployment is one the
-- viewer sees (dispatch_sees_project). It reads projects, so it runs as its owner: under row
-- security a private project the viewer does not see would not be read at all, and the viewer
-- would pass. Each policy's USING takes it once per statement, as (select ...) is an initplan.
-- WITH CHECK keeps the open viewer's arm: a request that writes an item of no project appends its
-- delta row under the request role (20261128230939's triggers), and that write must not be
-- refused; the fold that upserts the counts runs as the owner, which meets no policy.
--
-- CREATE FUNCTION writes pg_proc alone (pgmigrate's catalog-only kinds). ALTER POLICY rewrites
-- each policy's pg_policy row and takes ACCESS EXCLUSIVE on its table for the moment it runs,
-- bounded by the runner's lock_timeout; it reads no row of the table, and the two tables hold one
-- row per class and project, far below the census's table limit, so the census admits it. No row
-- is read, rewritten or refused, and the census answers 0. The release before this one reads the
-- counts under the old policy body, which this one replaces in place with the same name, so
-- rollback is an image rollback alone: the old build reads the rows, under the new USING, as a
-- build of this release does.

create function public.dispatch_viewer_sees_every_project() returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public
as $$
	select not exists (select 1 from public.projects every_project where not public.dispatch_sees_project(every_project.key))
$$;

alter policy viewer on public.search_coverage_project_deltas
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_deltas.project_key = '' then (select dispatch_viewer_open() and dispatch_viewer_sees_every_project())
			else (search_coverage_project_deltas.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_deltas.project_key)) end));

alter policy viewer on public.search_coverage_project_counts
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when search_coverage_project_counts.project_key = '' then (select dispatch_viewer_open() and dispatch_viewer_sees_every_project())
			else (search_coverage_project_counts.project_key = any((select dispatch_viewer_sees())::text[]) or dispatch_sees_project(search_coverage_project_counts.project_key)) end));
