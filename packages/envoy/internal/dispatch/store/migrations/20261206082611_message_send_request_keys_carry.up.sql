-- 20261206082611_message_send_request_keys_carry.up.sql: message_send_request_keys, and the keys
-- of messages.send_request_key carried into it, for a database that ran the first text of
-- 20261204090404 (releases legion-envoy-v35.126.1 to v35.127.x, none of them production). There
-- that version is recorded, and its replaces line accepts the row, so its new text never runs:
-- the table is missing, and every key stored before this release is in the old column.
--
-- The table is 20261204090404's, byte for byte apart from `if not exists`, so on every other
-- database, production and a new one, where 20261204090404 created it, the create does nothing.
-- The copy runs only where the old column exists, and copies each key the column holds: it reads
-- messages with a reader's ACCESS SHARE alone, which waits on no read or write of the release that
-- still serves. A row the table already holds is kept (`on conflict do nothing`). Where the column
-- does not exist, the branch does not run and the migration changes nothing.
--
-- The old column stays. Nothing reads or writes it any more, so it holds the keys it held, and
-- dropping it would take ACCESS EXCLUSIVE on messages.
create table if not exists message_send_request_keys (
  message_id uuid primary key,
  send_request_key text not null
);

do $$
begin
  if exists (
    select 1 from pg_catalog.pg_attribute
    where attrelid = 'messages'::regclass and attname = 'send_request_key' and not attisdropped
  ) then
    insert into message_send_request_keys (message_id, send_request_key)
    select id, send_request_key from messages where send_request_key is not null
    on conflict (message_id) do nothing;
  end if;
end $$;
