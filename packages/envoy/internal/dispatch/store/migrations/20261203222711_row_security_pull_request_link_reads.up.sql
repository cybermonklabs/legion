-- 20261203222711_row_security_pull_request_link_reads.up.sql — row security on
-- pull_request_link_reads (class R-repo of plan D4).
--
-- Class R-repo: pull_request_link_reads (20261202010918) holds one read of a pull request that a
-- change of an issue's links, or an overtaken or incomplete attribution, owes the merge window,
-- keyed by the pull request's repository, its canonical name in lower case, and its number; it
-- names no issue. The request role writes it: an issue write that changes the issue's links owes
-- the reads last in its own transaction (api's writeIssue, delivery.Attributor.QueueLinkedReads,
-- linkedReadsOwed), and a head write on the results path (delivery.UpsertPullRequestHead, through
-- the results read-through) makes a parked entry due (unparkLinkedRead) and owes a new read where
-- the write's attribution was overtaken (oweWindowReads). The window's reconcile reads, parks and
-- deletes it on the system pool (delivery.WindowReconcile), the window's snapshot reads it there
-- (delivery.LoadWindowSnapshot), and the boot's repository-rename pass
-- (store.RewriteRenamedRepositories) moves it to a repository's new name, as the owner.
--
-- Its rule is the repository rule, dispatch_repo_visible(repo), or the rule of its pull request,
-- dispatch_pull_request_visible(repo, number) (20261201042846_row_security_pull_request_reads),
-- and each arm keeps one of its writes from being refused:
--   - The issue write owes the read of each linked pull request of a repository the window runs
--     for whose head row it does not read open or merged, and it reads that row under the
--     viewer, so it owes a read of a pull request whose head row it cannot see as of one that has
--     no head row, whose rule is the repository rule. The repository arm passes both alike, so
--     an issue write that links a pull request credited to an issue the viewer does not see
--     commits as one that links a pull request Dispatch has not seen.
--   - The head write on the results path writes a head row its viewer passes by that row's own
--     policy (the issue it names, else its repository), and the read it owes is of that pull
--     request. The pull request's arm passes it by the same rule, so no head write the head's
--     policy admits is refused for the read it owes.
-- dispatch_repo_visible compares a repository by its lower case form, which is the form the row
-- stores. Each rule function runs as its owner (20261128165628_row_security_functions), so no
-- policy reads pull_request_heads, projects or issues under row security. The sequence
-- pull_request_link_read_generations, which each of these writes takes its generation from, is the
-- request role's to use, as every sequence of a class with a policy is.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the rule above. Only dispatch_app meets the third arm. The table's owner bypasses
-- row security, which is not forced, so the migrations, the system pool and the release before
-- this one, which run as the owner, read and write every row as before, and every other role (the
-- read login) passes the first arm. The policy names no role, so it is made before dispatch_app
-- exists (20261203222853_dispatch_app_role makes it after every row-security migration, and its
-- grant covers the tables made earlier). store.RowSecurityClasses names the table's class and
-- reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on pull_request_link_reads for the moment it runs, bounded by the runner's
-- lock_timeout and tried again as every lock wait is, and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.

alter table public.pull_request_link_reads enable row level security;
create policy viewer on public.pull_request_link_reads for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_link_reads.repo)
		or dispatch_pull_request_visible(pull_request_link_reads.repo, pull_request_link_reads.number))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_repo_visible(pull_request_link_reads.repo)
		or dispatch_pull_request_visible(pull_request_link_reads.repo, pull_request_link_reads.number));
