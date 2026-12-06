-- 20261206082611_message_send_request_keys_carry.up.sql: message_send_request_keys, and the keys
-- of messages.send_request_key carried into it, for a database that ran the first text of
-- 20261204090404 (releases legion-envoy-v35.126.1 to v35.127.x, none of them production). There
-- that version is recorded, and its replaces line accepts the row, so its new text never runs:
-- the table is missing, and every key stored before this migration runs is in the old column. A
-- Send that the release before stores while this release rolls keeps its key only in the old
-- column, which no build of this release reads; no production database ran that column.
--
-- The table is 20261204090404's, byte for byte apart from `if not exists`, so on every other
-- database, production and a new one, where 20261204090404 created it, the create does nothing.
--
-- The copy is one inline statement. It names no send_request_key column of messages, which a new
-- database and production do not have, so it reads the old column, where one exists, through the
-- row as jsonb. Its `exists` names no column of the outer row, so Postgres plans it once, as an
-- InitPlan, and gates the scan of messages on it (a Result node's One-Time Filter): where the
-- column does not exist the scan of messages is never executed, and the statement costs one index
-- read of pg_attribute (measured with EXPLAIN ANALYZE on PostgreSQL 18.6: "Seq Scan on messages m
-- (never executed)"; with the column and 50 keyed rows it inserted 50). It reads messages with a
-- reader's ACCESS SHARE only, which waits on no read or write of the release that still serves,
-- and writes only the new table; a row the table already holds is kept (`on conflict do
-- nothing`). It is no `do` block because the pre-deploy census refuses one: it cannot read which
-- relations a `do` block locks.
--
-- The old column stays: no build of this release reads or writes it, and dropping it would take
-- ACCESS EXCLUSIVE on messages.
create table if not exists message_send_request_keys (
  message_id uuid primary key,
  send_request_key text not null
);

insert into message_send_request_keys (message_id, send_request_key)
select m.id, to_jsonb(m)->>'send_request_key'
from messages m
where exists (
  select 1 from pg_catalog.pg_attribute
  where attrelid = 'messages'::regclass and attname = 'send_request_key' and not attisdropped
) and to_jsonb(m)->>'send_request_key' is not null
on conflict (message_id) do nothing;
