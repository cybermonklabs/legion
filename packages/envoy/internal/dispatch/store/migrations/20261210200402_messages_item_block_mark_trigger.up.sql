-- 20261210200402_messages_item_block_mark_trigger.up.sql
-- A message whose body starts with U+FEFF is owed a block index by this build's split, as
-- 20261210200401 owes a comment, a direct message included: its blocks are indexed as an issue
-- message's are (0144's precedent), so its rows hold the first block a build gave the mark to.
-- Its own migration, so the transaction holds messages' SHARE ROW EXCLUSIVE alone (0125's
-- precedent).
create trigger messages_item_block_mark_owed after insert or update of body on messages
  for each row when (substr(new.body, 1, 1) = U&'\FEFF')
  execute function item_block_mark_owe('message');
