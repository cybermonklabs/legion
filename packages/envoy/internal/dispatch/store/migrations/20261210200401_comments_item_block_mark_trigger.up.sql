-- 20261210200401_comments_item_block_mark_trigger.up.sql
-- A comment whose body starts with U+FEFF is owed a block index by this build's split
-- (20261210200400's item_block_mark_owed), on insert and on an update of its body that leaves it
-- starting with the mark, whichever build writes it: a build that gives the mark to the first
-- block indexes the comment with that block during a roll and after a rollback. A comment this
-- build writes is owed too, and the drain finds its blocks standing and writes nothing but the
-- settle of its row.
-- The test reads the body's first character alone (substr), which reads a slice of a body stored
-- out of line rather than the whole of it.
-- Its own migration, so the transaction holds comments' SHARE ROW EXCLUSIVE alone (0123's
-- precedent).
create trigger comments_item_block_mark_owed after insert or update of body on comments
  for each row when (substr(new.body, 1, 1) = U&'\FEFF')
  execute function item_block_mark_owe('comment');
