-- 20261202081227_row_security_search_records.up.sql — row security on search_records (class SR of plan D4).
--
-- Class SR: search_records (20261130120654) holds one search: the words a viewer searched for, the
-- projects its filters named and the results it was shown, under its caller as the access log
-- names it (caller_kind, caller_id). A row is visible only to the viewer who made it, and only
-- within the projects that viewer still sees, through the rule functions
-- 20261202081226_row_security_project_controllers makes: dispatch_search_record_visible, which runs
-- as its owner so that a private project the viewer does not see is not read as no project, and
-- dispatch_search_record_made_by_viewer, the record's maker.
--
-- The policy's USING is the three arms below, the last dispatch_search_record_visible. Its WITH
-- CHECK is the record's maker alone: a search stores its record as dispatch_app under the
-- searcher's viewer (api's insertSearchRecord, on a copy of the request's context), and a record
-- of a search over a project the searcher does not see is still the searcher's own record, which
-- the read route lists to the readers who see that project, so the check refuses no record a
-- search makes. The read route reads the table as the owner, under searchRecordSeenSQL (api's
-- ownerReadRules), and the sweep deletes on the system pool, so neither meets the policy.
--
-- search_records gets row security, not forced, and one policy named viewer, for all commands and
-- to public, whose first two arms are the same in USING and WITH CHECK: the statement does not run
-- as the request role (dispatch_request_role), or the viewer is open while no project is private
-- (the R5 fast path). Only dispatch_app meets the rest. The table's owner bypasses row security,
-- which is not forced, so the migrations, the system pool and the release before this one, which
-- run as the owner, read and write every row as before, and every other role (the read login)
-- passes the first arm. The policy names no role, so it is made before dispatch_app exists
-- (20261209203104_dispatch_app_role makes it, and its grant covers the table, made earlier).
-- store.RowSecurityClasses names the table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on search_records for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row, so the census admits the migration at any
-- table size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

alter table public.search_records enable row level security;
create policy viewer on public.search_records for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_visible(search_records.filters, search_records.caller_kind, search_records.caller_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_made_by_viewer(search_records.caller_kind, search_records.caller_id));
