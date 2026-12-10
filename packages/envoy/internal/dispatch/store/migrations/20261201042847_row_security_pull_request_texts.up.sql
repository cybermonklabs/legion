-- 20261201042847_row_security_pull_request_texts.up.sql — row security on pull_request_texts (class R-repo, store.RowSecurityRepositories).
--
-- Class R-repo: pull_request_texts (20261130131125) holds the title, body and commit messages of
-- one pull request, a child of its pull_request_heads row by its foreign key: the rule of that pull
-- request, dispatch_pull_request_visible (20261201042846_row_security_commit_pull_reads), which
-- answers the rule of the stored head row (its issue where it names one, else its repository) and
-- the repository rule where no head row is stored. So the title and body of a pull request of an
-- issue a viewer cannot see stay hidden from a viewer who reads the repository.
--
-- pull_request_texts gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private (the
-- R5 fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. No other statement of this
-- release reads or writes it under the request role: the boot's repository-rename pass writes it on
-- the system pool, as the owner. A policy names no role, so it is made before dispatch_app exists
-- (20261209203104_dispatch_app_role, the last migration of this release, makes it).
-- store.RowSecurityClasses names the table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on pull_request_texts for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row, so the census admits the migration at any
-- table size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

alter table public.pull_request_texts enable row level security;
create policy viewer on public.pull_request_texts for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_texts.repo, pull_request_texts.number))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_pull_request_visible(pull_request_texts.repo, pull_request_texts.number));
