-- 20261201042846_row_security_pull_request_reads.up.sql — row security on the tables of GitHub's reads of a pull request, which the merge of main brought (class R-repo of plan D4, INFRA-6168).
--
-- Class R-repo: pull_request_reads_owed (20261130131123), pull_request_texts (20261130131125),
-- pull_request_attribution_moves (20261130131129) and commit_pull_reads (20261130131132), each
-- holding rows of a repository (repo), as the delivery tables do
-- (20261128165638_row_security_repositories):
--
--   commit_pull_reads               a commit of a repository and the moment before which GitHub is
--                                   not asked again for its pull requests. It names no pull
--                                   request and no issue: the repository rule,
--                                   dispatch_repo_visible(repo), as branch_commits and commit_holds.
--   pull_request_texts              the title, body and commit messages of one pull request, a
--                                   child of its pull_request_heads row by its foreign key: the
--                                   rule of that pull request, dispatch_pull_request_visible.
--   pull_request_reads_owed         one pull request owed a read of GitHub; it holds no issue:
--                                   the rule of that pull request, dispatch_pull_request_visible.
--   pull_request_attribution_moves  one pull request with the issue it left and the issue it
--                                   reached (from_key, to_key): each issue it names, through
--                                   dispatch_issue_visible, so a viewer who sees one of the two
--                                   does not read the other's key; a row that names no issue
--                                   passes the repository rule.
--
-- dispatch_pull_request_visible(repo, number) is the rule of a pull request for a row that holds
-- no issue column of its own. Where pull_request_heads stores the pull request, it answers the
-- rule that row's own policy applies (dispatch_issue_or_repo_visible: its issue where it names
-- one, else its repository); where it stores none, the repository rule. So a viewer reads the
-- texts and the owed read of exactly the pull requests whose head row it reads, and the title and
-- body of a pull request of an issue it cannot see stay hidden from a viewer who reads the
-- repository, as pull_request_heads and delivery_pull_requests hide that pull request's own row.
-- It runs as its owner, as every rule function does (20261128165628_row_security_functions), so no
-- policy reads pull_request_heads under row security.
--
-- The triggers of pull_request_heads (pull_request_heads_older_read and
-- pull_request_heads_unread_write, 20261130131122 to 20261130131128) owe a read, a row of
-- pull_request_reads_owed, as their invoker, and the request role writes pull_request_heads on the
-- results path (delivery.Attributor.ReadThroughCommitPulls). The row they owe is of the pull
-- request the statement updates, whose stored head row passed pull_request_heads' policy for that
-- statement, so pull_request_reads_owed's policy passes it by the same rule, and no write the
-- head's policy admits is refused for the read it owes. No other statement of this release reads
-- or writes the four tables under the request role: the boot's repository-rename pass writes them
-- on the system pool, as the owner.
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
-- CREATE FUNCTION, ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: the last
-- two each take ACCESS EXCLUSIVE on their table for the moment they run, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and read no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.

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

alter table public.pull_request_texts enable row level security;
create policy viewer on public.pull_request_texts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_texts.repo, pull_request_texts.number))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_texts.repo, pull_request_texts.number));

alter table public.pull_request_reads_owed enable row level security;
create policy viewer on public.pull_request_reads_owed for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_reads_owed.repo, pull_request_reads_owed.number))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_reads_owed.repo, pull_request_reads_owed.number));

alter table public.pull_request_attribution_moves enable row level security;
create policy viewer on public.pull_request_attribution_moves for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when pull_request_attribution_moves.from_key is null and pull_request_attribution_moves.to_key is null
			then dispatch_repo_visible(pull_request_attribution_moves.repo)
		else (pull_request_attribution_moves.from_key is null or dispatch_issue_visible(pull_request_attribution_moves.from_key))
			and (pull_request_attribution_moves.to_key is null or dispatch_issue_visible(pull_request_attribution_moves.to_key)) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when pull_request_attribution_moves.from_key is null and pull_request_attribution_moves.to_key is null
			then dispatch_repo_visible(pull_request_attribution_moves.repo)
		else (pull_request_attribution_moves.from_key is null or dispatch_issue_visible(pull_request_attribution_moves.from_key))
			and (pull_request_attribution_moves.to_key is null or dispatch_issue_visible(pull_request_attribution_moves.to_key)) end));
