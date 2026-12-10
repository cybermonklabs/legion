-- 20261201042846_row_security_commit_pull_reads.up.sql — row security on commit_pull_reads, and dispatch_pull_request_visible (class R-repo, store.RowSecurityRepositories).
--
-- Class R-repo: commit_pull_reads (20261130131132) holds a commit of a repository and the moment
-- before which GitHub is not asked again for its pull requests. It names no pull request and no
-- issue: the repository rule, dispatch_repo_visible(repo), as branch_commits and commit_holds.
--
-- dispatch_pull_request_visible(repo, number) is the rule of a pull request for a row that holds
-- no issue column of its own, which the policies of pull_request_texts (20261201042847) and
-- pull_request_reads_owed (20261201042848) call. Where pull_request_heads stores the pull request,
-- it answers the rule that row's own policy applies (dispatch_issue_or_repo_visible: its issue
-- where it names one, else its repository); where it stores none, the repository rule. So a viewer
-- reads the texts and the owed read of exactly the pull requests whose head row it reads, and the
-- title and body of a pull request of an issue it cannot see stay hidden from a viewer who reads
-- the repository, as pull_request_heads and delivery_pull_requests hide that pull request's own
-- row. It runs as its owner, as every rule function does (20261128165628_row_security_functions),
-- so no policy reads pull_request_heads under row security. This migration makes it, before the
-- first policy that calls it.
--
-- commit_pull_reads gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private (the
-- R5 fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. A policy names no role, so it
-- is made before dispatch_app exists (20261209203104_dispatch_app_role, the last migration of this
-- release, makes it). store.RowSecurityClasses names the table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- CREATE FUNCTION, ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: the last
-- two each take ACCESS EXCLUSIVE on commit_pull_reads for the moment they run, bounded by the
-- runner's lock_timeout and tried again as every lock wait is, and read no row, so the census
-- admits the migration at any table size (pgmigrate's catalog-only kinds). The table has a
-- migration of its own because each of these migrations takes at most one lock of SHARE or
-- stronger (plan v140, rd-merge condition 10): the migration holds no table while it waits for
-- another, so no request can close a lock cycle with it. No row is read, rewritten or refused, and
-- the census answers 0. Rollback is an image rollback: the release before this one runs as the
-- owner, meets no policy and calls no function this migration makes.

create function public.dispatch_pull_request_visible(repo text, number integer) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(
		(select public.dispatch_issue_or_repo_visible(head.issue_key, head.repo)
			from public.pull_request_heads head where head.repo = $1 and head.number = $2),
		public.dispatch_repo_visible($1))
$$;

alter table public.commit_pull_reads enable row level security;
create policy viewer on public.commit_pull_reads for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(commit_pull_reads.repo))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(commit_pull_reads.repo));
