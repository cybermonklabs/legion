-- 20261206113030_row_security_message_send_request_keys.up.sql — row security on message_send_request_keys (class MC, store.RowSecurityThroughMessage).
--
-- Class MC: message_send_request_keys (20261204090404, or 20261206082611 on a database that ran
-- that version's first text), the request key of a direct Send, one row for each message that has
-- one, through the message it names (message_id), via dispatch_message_id_visible, as
-- message_deliveries (20261128165743_row_security_message_deliveries) and every other row of a
-- message, each by its table's own class MC migration (20261128165743 to 20261128165747). A
-- request writes and reads it under its viewer in two places: the transaction that stores a direct
-- Send inserts its key in the write batch that inserts the message, right after the message
-- (api's createStoredMessage), so the key's check reads the row whose own check the message's
-- insert passed, as the batch's insert of the message's first delivery attempt does; and the agent
-- conversation reads, v1 and v2, read the keys of the messages of the viewer's own that they have
-- just read under that viewer (api's sendRequestKeys, from readAgentConversations), so the policy
-- hides no key they ask for. A read at a cut reads it beside the messages shadow, joined by the
-- message's id (asof.CutReadTables), under its own row security. The carry (20261206082611) writes
-- it as the owner, and no write changes or deletes a row after its insert. So the policy holds
-- every request-role read or write to the message's viewer: a viewer who does not see a message
-- reads no key of it.
--
-- The table gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's non-inlined owner-run predicate. Only dispatch_app meets the
-- predicate. The table's owner bypasses row security, which is not forced, so the migrations, the
-- system pool and the release before this one, which run as the owner, read and write every row as
-- before, and every other role (the read login) passes the first arm. A policy names no role, so
-- it is made before dispatch_app exists (the last migration of this release makes it, and its grant
-- covers this table). store.RowSecurityClasses names each table's class and reason, and
-- store.TestEveryTableIsClassedForRowSecurity holds them to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on its table for the moment it runs and reads no row, so the census admits the
-- migration at any table size (pgmigrate's catalog-only kinds). No row is read, rewritten or
-- refused, and the census answers 0. Rollback is an image rollback: the release before this one
-- runs as the owner and meets no policy.
--
-- It sorts after 20261206082611, which makes the table on a database that ran the first text of
-- 20261204090404, and after main's newest migration, 20261206113015; it names no role, so it comes
-- before 20261209203104_dispatch_app_role.

alter table public.message_send_request_keys enable row level security;
create policy viewer on public.message_send_request_keys for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_message_id_visible(message_send_request_keys.message_id))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_message_id_visible(message_send_request_keys.message_id));
