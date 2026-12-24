-- 0144_messages_item_blocks_trigger.up.sql
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:4beca25108f0eef0ec429e9ea833f8d4ece48187f4002ffb4e4acdef6702263c
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:71f40210b81bfbf583bdbc42d8c864cee70196899f80c452d5b305e56f26d353
--
-- A message any build inserts, a direct message included, is owed a block index (0142's
-- message_block_state.owed_at), as 0143 owes a comment. No route edited a message when this was
-- written, so only an insert owes it; 20261110224508_post_corrections.up.sql adds PATCH
-- /api/v1/messages/{id} and makes this trigger the comment twin of 0143, so an edit of a body
-- owes an index too.
--
-- Then every message already stored is owed too, in the same transaction, after the trigger:
-- the trigger holds messages SHARE ROW EXCLUSIVE until the commit, so no message is written
-- between the two. Its own migration, so the transaction holds messages' lock alone (0125's
-- precedent).
--
-- This migration attaches `item_blocks_owe` to `messages`, `after insert`. The seed reads
-- `messages` once. Readers do not wait behind `SHARE ROW EXCLUSIVE`; writers do.
-- The seed inserts owed work into `0142`'s new table instead of rewriting stored rows.
-- replaces: 0144_messages_item_blocks_trigger.up.sql sha256:444edd008e260a04d294dd12d5c2b46ad01bbf07e424d4f37e9898a02864f005
create trigger messages_item_blocks_owed after insert on messages
  for each row execute function item_blocks_owe('message');

insert into message_block_state (message_id, owed_at)
select id, now() from messages
on conflict do nothing;
