-- 20261202101357_row_security_merge_window_verdicts.up.sql — row security on the merge window's
-- verdict, pass and link-read tables (class R-repo of plan D4).
--
-- Class R-repo: merge_window_verdicts (20261129143843), merge_window_passes and
-- merge_window_post_attempts (20261129191113, whose repo 20261202010919 adds) and
-- pull_request_link_reads (20261202010918) each hold rows of a repository (repo, with no issue_key
-- column), through dispatch_repo_visible(repo), as 20261130162054_row_security_merge_window does
-- for the window's other tables. The merge window's evaluator, its reconcile and the boot's
-- repository-rename pass read and write them on the system pool as the owner. An issue write
-- that changes the issue's links writes pull_request_link_reads in its own transaction
-- (delivery.Attributor.QueueLinkedReads), on the request pool, so that write passes the policy for
-- a pull request of a repository its viewer sees. A row of merge_window_post_attempts that names no
-- repository (repo '') passes only the first two arms.
--
-- Each table below gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private
-- (the R5 fast path), or the repository rule. Only dispatch_app meets the third arm. The table's
-- owner bypasses row security, which is not forced, so the migrations, the system pool and the
-- release before this one, which run as the owner, read and write every row as before, and every
-- other role (the read login) passes the first arm. A policy names no role, so it is made before
-- dispatch_app exists (20261203163700_dispatch_app_role makes it after every row-security
-- migration, and its grant covers the tables and sequences made earlier).
-- store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the census
-- answers 0. Rollback is an image rollback: the release before this one runs as the owner and
-- meets no policy.

alter table public.merge_window_verdicts enable row level security;
create policy viewer on public.merge_window_verdicts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_verdicts.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_verdicts.repo));

alter table public.merge_window_passes enable row level security;
create policy viewer on public.merge_window_passes for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_passes.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_passes.repo));

alter table public.merge_window_post_attempts enable row level security;
create policy viewer on public.merge_window_post_attempts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_post_attempts.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_post_attempts.repo));

alter table public.pull_request_link_reads enable row level security;
create policy viewer on public.pull_request_link_reads for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_link_reads.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_link_reads.repo));
