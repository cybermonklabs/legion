-- 0143_comments_item_blocks_trigger.up.sql
-- replaces: 0143_comments_item_blocks_trigger.up.sql sha256:422bc7150eb727fc1e25411215f3d233e1697e7109f5bc90cc5e23e15bb57cd4
--
-- A comment any build writes, on insert and on an edit of its body, is owed a block index
-- (0142's comment_block_state.owed_at). A block-aware build indexes the comment later in the same
-- transaction, which clears owed_at, so a comment still owed was written by a build without the
-- index, during the roll or after a rollback, and the server's block index reconciliation drains
-- it.
--
-- Then every comment already stored is owed too. The seed runs after the trigger, in the same
-- transaction: the trigger holds comments SHARE ROW EXCLUSIVE until the commit, so no comment is
-- written between the two and none is left without a state row. Its own migration, so the
-- transaction holds comments' lock alone (0123's precedent).
--
-- This migration attaches `item_blocks_owe` to `comments`, `after insert or update of body`. The
-- seed reads `comments` once. Readers do not wait behind `SHARE ROW EXCLUSIVE`; writers do.
-- The only writes insert new work owed into `0142`'s new table, not rewrites of stored rows.
-- replaces: 0143_comments_item_blocks_trigger.up.sql sha256:555ca9f2d21034677764b72187ff9d8422fa0bb9562212327e1bfbbec84c5b63
create trigger comments_item_blocks_owed after insert or update of body on comments
  for each row execute function item_blocks_owe('comment');

insert into comment_block_state (comment_id, owed_at)
select id, now() from comments
on conflict do nothing;
