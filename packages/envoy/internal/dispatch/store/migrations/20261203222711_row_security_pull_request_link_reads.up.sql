-- 20261203222711_row_security_pull_request_link_reads.up.sql — row security on
-- pull_request_link_reads (class R-repo of plan D4).
--
-- Class R-repo: pull_request_link_reads (20261202010918) holds one read of a pull request that a
-- change of an issue's links, or an overtaken, incomplete or refused attribution, owes the merge
-- window, keyed by the pull request's repository, its canonical name in lower case, and its
-- number; it names no issue. A request writes it in two places. An issue write that changes the
-- issue's links owes the reads last in its own transaction (api's writeIssue,
-- delivery.Attributor.QueueLinkedReads, linkedReadsOwed). A head write on the results path
-- (delivery.UpsertPullRequestHead, through the results read-through, and
-- delivery.Attributor.FreshPullRequestHead, through the results read's refresh) makes a parked
-- entry due (unparkLinkedRead) and owes a new read where the write's attribution was overtaken
-- (oweWindowReads), incomplete (incompleteWindowAttribution) or refused by GitHub
-- (stampRefusedWindowHead). The window's reconcile reads, parks and deletes it on the system pool
-- (delivery.WindowReconcile), the window's snapshot reads it there (delivery.LoadWindowSnapshot),
-- and the boot's repository-rename pass (store.RewriteRenamedRepositories) moves it to a
-- repository's new name, as the owner.
--
-- Its rule is the repository rule, dispatch_repo_visible(repo), or the rule of its pull request,
-- dispatch_pull_request_visible(repo, number) (20261201042846_row_security_pull_request_reads),
-- and it guards every read of the request role. A write a request makes of it that the rule could
-- refuse or hide runs as the owner, since a write's own bookkeeping row never refuses that write:
--   - The issue write owes the read of the pull request of a link the caller wrote, which may name
--     a repository and a head row the caller does not see, so it owes the reads as the owner
--     (store.QueueAsOwner), and its read of the head rows runs as the owner too.
--   - The head write's unpark and its reads owed for an overtaken attribution and for a refused
--     read are of the pull request whose row the write stores or stamps under the viewer. The rule
--     of that pull request finds the head row by the repository as GitHub spells it while the read
--     is keyed in lower case, and the stamped row may be kept under the name its repository was
--     renamed away from while the read is keyed by the canonical name, so each runs as the owner
--     (store.QueueAsOwner, store.AsOwnerIn), the refused read's with the stamp it shares a
--     statement with.
--   - The head write's read owed for an incomplete attribution runs under the request role because
--     no request reaches that statement: only delivery.Attributor.FreshPullRequestHead sets
--     windowAttributionPending, and only for a head GitHub answers as open, while the only refresh
--     on the request pool, api's refreshMerge (api/results_merge.go), refreshes merged rows.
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
