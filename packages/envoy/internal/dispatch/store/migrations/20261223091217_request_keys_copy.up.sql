-- 20261223091217_request_keys_copy.up.sql
--
-- The copy of each keyed message write's recovery point to its comment key: a request_keys row whose
-- recovery holds message_id takes comment_id beside it, the same id, so a keyed write repeated on
-- release 1 recovers the post the first write made as its comment. A row whose comment_id already
-- holds it is not written.
--
-- It runs under the mirroring guard, so the keys' mirror (20261223091123) fires nothing back. The
-- update writes recovery alone, which request_keys_wire_answer does not watch, and takes ROW
-- EXCLUSIVE on request_keys and the row lock of each row it writes, which a replay of that key waits
-- on until this migration commits. Half a second, shorter than deadlock_timeout, makes a lock cycle
-- with a base transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads recovery's message_id alone.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

update request_keys set recovery = recovery || jsonb_build_object('comment_id', recovery->'message_id')
where recovery ? 'message_id' and recovery->'comment_id' is distinct from recovery->'message_id';
