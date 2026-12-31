-- replaces: 20261206082611_message_send_request_keys_carry.up.sql sha256:3a9401481671ff4d981b69cfee384cc7339cd4a76e13bf86c48f573cb550d7e5
-- replaces: 20261206082611_message_send_request_keys_carry.up.sql sha256:1b44929429932d2145b1101426ef8e2ef8160a5daa1cc6f6a5c70d1bd9bc9c31
create table if not exists message_send_request_keys (
  message_id uuid primary key,
  send_request_key text not null
);

insert into message_send_request_keys (message_id, send_request_key)
select m.id, to_jsonb(m)->>'send_request_key'
from messages m
where (select to_jsonb(x) ? 'send_request_key' from messages x limit 1)
  and to_jsonb(m)->>'send_request_key' is not null
on conflict (message_id) do nothing;
