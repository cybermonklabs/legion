-- 20261202101358_row_security_pull_request_closes.up.sql — row security on pull_request_closes
-- (class I of plan D4).
--
-- Class I: pull_request_closes (20261202061244) holds one row per pull request, issue, rule and
-- entry of the stale pull request close pass, keyed by its id, with the issue it names in
-- issue_key (a foreign key to issues). The pass (internal/dispatch/prclose) reads and writes it on
-- the system pool, and the boot's repository-rename pass (store.RewriteRenamedRepositories)
-- rewrites its repo there. It takes the issue policy 20261128165630_row_security_issue_rows gives
-- issue_external_links: a row passes where its issue passes the project rule
-- (dispatch_issue_visible), which runs as its owner, so the policy never reads issues under row
-- security.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the issue rule. Only dispatch_app meets the third arm. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The policy names no role, so it is made before
-- dispatch_app exists (20261203094600_dispatch_app_role makes it after every row-security
-- migration, and its grant covers the tables made earlier). store.RowSecurityClasses names the
-- table's class and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the
-- catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on pull_request_closes for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and reads no row, so the census admits the migration at
-- any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or refused, and the
-- census answers 0. Rollback is an image rollback: the release before this one runs as the owner
-- and meets no policy.

alter table public.pull_request_closes enable row level security;
create policy viewer on public.pull_request_closes for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(pull_request_closes.issue_key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(pull_request_closes.issue_key));
