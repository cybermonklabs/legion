-- replaces: 0127_asks_block_id_key.up.sql sha256:eb24630ab050a177ad1c442792a7b329a2b44b9887ea110a2340d18e7d000a27
-- replaces: 0127_asks_block_id_key.up.sql sha256:4369095ea030df9722daa3b84d49723e9109e8f58b1bb534a8c237657e7042d8
-- replaces: 0127_asks_block_id_key.up.sql sha256:5e5ca011a3720c8bb8804990587171ec74ccfdedbd966c72dba226d84121a8b2
create function block_id_key(id text) returns bytea
  language sql immutable strict parallel safe
  as $$ select sha256(decode(replace(id, E'\\', E'\\\\'), 'escape')) $$;

drop index asks_block_id_unique;
create unique index asks_block_id_unique
  on asks (block_artifact_id, block_id_key(block_id))
  where block_id is not null;

drop index asks_anchor_block_id_idx;
create index asks_anchor_block_id_idx
  on asks ((anchor->>'artifact_id'), block_id_key(anchor->>'block_id'))
  where anchor->>'block_id' is not null;
