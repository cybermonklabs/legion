-- replaces: 20261107194001_item_block_state_windows_owed.up.sql sha256:1a6fc04bb8c1e1cce8eb67a4c62ac2380a36c0b4cd002db82388ef1e0554b1dc
-- replaces: 20261107194001_item_block_state_windows_owed.up.sql sha256:e0f8ec5ea60757bbc593817a6eaae8e0c51d5918224a3bdc4a982e31f213f1a7
alter table comment_block_state add column windows_owed_at timestamptz;
alter table message_block_state add column windows_owed_at timestamptz;
alter table ask_block_state add column windows_owed_at timestamptz;

create or replace function item_blocks_owe() returns trigger language plpgsql as $$
begin
  if tg_argv[0] = 'comment' then
    insert into comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into message_block_state (message_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$$;

create index comment_block_state_windows_owed on comment_block_state (comment_id) where windows_owed_at is not null;
create index message_block_state_windows_owed on message_block_state (message_id) where windows_owed_at is not null;
create index ask_block_state_windows_owed on ask_block_state (ask_id) where windows_owed_at is not null;
