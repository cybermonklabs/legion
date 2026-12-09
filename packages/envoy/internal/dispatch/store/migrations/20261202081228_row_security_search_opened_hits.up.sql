-- 20261202081228_row_security_search_opened_hits.up.sql — row security on search_opened_hits (class SH of plan D4).
--
-- Class SH: search_opened_hits (20261130120654) holds a hit a person opened from a search, by the
-- search's id: it follows the record it names (dispatch_search_record_id_visible, which
-- 20261202081226_row_security_project_controllers makes, reads the record by id as the owner and
-- asks dispatch_search_record_visible, so the policy does not expand search_records' policy inside
-- its own), for USING and WITH CHECK alike. The opened-hit route reads the record and writes the
-- hit as dispatch_app under the opener's viewer (api's storeSearchOpenedHit), so a hit on another
-- viewer's record, or on a record over a project the opener no longer sees, while a project is
-- private, answers as a record no search has. The read route reads the table as the owner, under
-- searchRecordSeenSQL (api's ownerReadRules), and the sweep deletes on the system pool, so neither
-- meets the policy.
--
-- search_opened_hits gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private (the
-- R5 fast path), or the record's rule. Only dispatch_app meets the rule. The table's owner bypasses
-- row security, which is not forced, so the migrations, the system pool and the release before this
-- one, which run as the owner, read and write every row as before, and every other role (the read
-- login) passes the first arm. The policy names no role, so it is made before dispatch_app exists
-- (20261209203104_dispatch_app_role makes it, and its grant covers the table, made earlier).
-- store.RowSecurityClasses names the table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on search_opened_hits for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row, so the census admits the migration at any
-- table size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

alter table public.search_opened_hits enable row level security;
create policy viewer on public.search_opened_hits for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_id_visible(search_opened_hits.search_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_search_record_id_visible(search_opened_hits.search_id));
