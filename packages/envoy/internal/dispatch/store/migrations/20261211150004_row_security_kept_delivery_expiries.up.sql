-- 20261211150004_row_security_kept_delivery_expiries.up.sql — row security on kept_delivery_expiries (class PB, store.RowSecurityCommentOrMessage).
--
-- Class PB: the record of a kept copy's end goes through the post it names, its comment or its
-- message (post_kind, post_id), as comment_deliveries and message_deliveries go through theirs.
--
-- kept_delivery_expiries (20261127073000) gets row security, not forced, and one policy named
-- viewer, for all commands and to public, whose USING and WITH CHECK are the same three arms: the
-- statement does not run as the request role (dispatch_request_role), or the viewer is open while
-- no project is private (the fast path), or the class's predicate: dispatch_comment_visible of
-- post_id for a comment's row, else dispatch_message_id_visible of post_id, since the table's check
-- admits no post_kind but 'comment' and 'message'. Only dispatch_app meets the predicate. The
-- table's owner bypasses row security, which is not forced, so the migrations, the system pool,
-- the outbox's pool, which records and prunes the rows (outbox's settleKeptDelivery and
-- pruneKeptDeliveryExpiries), and the release before this one, which run as the owner, read and
-- write every row as before, and every other role (the read login) passes the first arm. The API
-- reads a row under the sender's viewer in the transaction that settles the post's attempt (api's
-- keptDeliveryExpired), and that sender sees the post it sends. The first two arms each read only
-- the settings and are read once per statement. A policy names no role, so it is made before
-- dispatch_app exists (the role migration makes it, and grants the role every
-- table as it grants every other). The catalog check holds its grants.
-- store.RowSecurityClasses names the table's class and reason,
-- and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on kept_delivery_expiries for the moment it runs, bounded by the runner's lock_timeout
-- and tried again as every lock wait is, and reads no row. The table has a migration of its own
-- because each of these migrations takes at most one lock of SHARE or stronger: the migration holds
-- no table while it waits for another, so no request can close a lock cycle with it. No row is
-- read, rewritten or refused. Rollback is an image rollback: the release before this one runs as
-- the owner and meets no policy.

alter table public.kept_delivery_expiries enable row level security;
create policy viewer on public.kept_delivery_expiries for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when kept_delivery_expiries.post_kind = 'comment' then dispatch_comment_visible(kept_delivery_expiries.post_id)
		else dispatch_message_id_visible(kept_delivery_expiries.post_id) end))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or (case when kept_delivery_expiries.post_kind = 'comment' then dispatch_comment_visible(kept_delivery_expiries.post_id)
		else dispatch_message_id_visible(kept_delivery_expiries.post_id) end));
