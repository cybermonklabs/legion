-- 0123_comments_block_grammar_trigger.up.sql
-- replaces: 0123_comments_block_grammar_trigger.up.sql sha256:195432830f26b384814006287fa2b1d10607bdb36e8d7530b0c953f4ab578797
-- A comment whose body holds `#b-`, written by any build, is owed an index with the block grammar
-- (0121's block_grammar_owed). Its own migration, so the transaction holds comments' lock alone
-- (0075's precedent).
--
-- This migration attaches `block_grammar_owe` to `comments`, `after insert or update of body`. A
-- build that predates the grammar does not index the owed rows itself. Adding the trigger takes
-- `SHARE ROW EXCLUSIVE` on `comments` alone; a write waits while a read does not. It touches no
-- row.
-- replaces: 0123_comments_block_grammar_trigger.up.sql sha256:374052dd0714e3046f912b28712c204b35c5efa7bd388338455b6843c9c9d26f
create trigger comments_block_grammar_owed after insert or update of body on comments
  for each row when (new.body like '%#b-%') execute function block_grammar_owe('comment');
