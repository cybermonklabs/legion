-- 20261128165741_row_security_post_body_history.up.sql — row security on post_body_history (class PB, store.RowSecurityCommentOrMessage).
--
-- Class PB: an edit's history goes through its comment or its message, whichever is set.
--
-- post_body_history gets row security, not forced, and one policy named viewer, for all commands
-- and to public, whose USING and WITH CHECK are the same three arms: the statement does not run as
-- the request role (dispatch_request_role), or the viewer is open while no project is private (the
-- R5 fast path), or the class's predicate. Only dispatch_app meets the predicate. The table's
-- owner bypasses row security, which is not forced, so the migrations, the system pool and the
-- release before this one, which run as the owner, read and write every row as before, and every
-- other role (the read login) passes the first arm. The first two arms each read only the settings
-- and are read once per statement. A policy names no role, so it is made before dispatch_app
-- exists (the last migration of this release makes it). store.RowSecurityClasses names the table's
-- class and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on post_body_history for the moment it runs, bounded by the runner's lock_timeout and
-- tried again as every lock wait is, and reads no row, so the census admits the migration at any
-- table size (pgmigrate's catalog-only kinds). The table has a migration of its own because each
-- of these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition
-- 10): the migration holds no table while it waits for another, so no request can close a lock
-- cycle with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an
-- image rollback: the release before this one runs as the owner and meets no policy.

alter table public.post_body_history enable row level security;
create policy viewer on public.post_body_history for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when post_body_history.comment_id is not null then dispatch_comment_visible(post_body_history.comment_id)
		else dispatch_message_id_visible(post_body_history.message_id) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when post_body_history.comment_id is not null then dispatch_comment_visible(post_body_history.comment_id)
		else dispatch_message_id_visible(post_body_history.message_id) end));
