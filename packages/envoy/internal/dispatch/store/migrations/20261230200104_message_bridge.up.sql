-- 20261230200104_message_bridge.up.sql
--
-- Cut to its table: the triggers and the functions of the bridge are left out here.
set local lock_timeout = '500ms';

create table comment_block_texts_owed (
  comment_id uuid not null references comments (id) on delete cascade,
  revision bigint not null,
  body_sha256 text not null,
  blocks jsonb not null,
  primary key (comment_id, revision)
);
