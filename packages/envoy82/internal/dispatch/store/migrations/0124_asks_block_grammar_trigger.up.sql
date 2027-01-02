-- replaces: 0124_asks_block_grammar_trigger.up.sql sha256:1f484f1624cd80c95d57f82353d987244ad2ac2da93ce020732978a80bb4e499
-- replaces: 0124_asks_block_grammar_trigger.up.sql sha256:e7897f89aee4a4e60e2340b884514ea996c92864f56d6a56fafae43be8b43d6e
-- replaces: 0124_asks_block_grammar_trigger.up.sql sha256:b2f3ae0b564b0f9d13f416fbea15b2b3f83a18ceab9fa6f5fee57f981f39771f
create trigger asks_block_grammar_owed after insert or update of question on asks
  for each row when (new.question like '%#b-%') execute function block_grammar_owe('ask');
