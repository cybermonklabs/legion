-- 20261130162054_row_security_merge_window.up.sql — row security on the merge window tables, which the merge of main brought (class R-repo of plan D4, INFRA-6168).
--
-- Class R-repo: pull_request_reviews (20261129073059), merge_window_merge_groups (20261129073229),
-- merge_window_repositories (20261129073547), pull_request_window_facts (20261129073743) and
-- pull_request_window_checks (20261129192543), each holding rows of a repository (repo, with no
-- issue_key column), through dispatch_repo_visible(repo), as the delivery tables do
-- (20261128165638_row_security_repositories). The delivery intake and WindowReconcile write them
-- on the system pool as the owner, so these policies hold any request-role read or write to a
-- viewer who sees the row's repository.
--
-- Each table below gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private
-- (the R5 fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. A policy names no role, so
-- it is made before dispatch_app exists (the last migration of this release makes it).
-- store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs, bounded by the runner's lock_timeout and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the census
-- answers 0. Rollback is an image rollback: the release before this one runs as the owner and
-- meets no policy.

alter table public.pull_request_reviews enable row level security;
create policy viewer on public.pull_request_reviews for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_reviews.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_reviews.repo));

alter table public.merge_window_merge_groups enable row level security;
create policy viewer on public.merge_window_merge_groups for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_merge_groups.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_merge_groups.repo));

alter table public.merge_window_repositories enable row level security;
create policy viewer on public.merge_window_repositories for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_repositories.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(merge_window_repositories.repo));

alter table public.pull_request_window_facts enable row level security;
create policy viewer on public.pull_request_window_facts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_window_facts.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_window_facts.repo));

alter table public.pull_request_window_checks enable row level security;
create policy viewer on public.pull_request_window_checks for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_window_checks.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_window_checks.repo));
