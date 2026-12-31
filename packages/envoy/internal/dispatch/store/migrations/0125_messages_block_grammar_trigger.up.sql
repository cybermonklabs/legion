-- replaces: 0125_messages_block_grammar_trigger.up.sql sha256:183d3bee1c30472cf8d5cdd19bd11432d041f510607d491fa984daf0d97f15e1
-- replaces: 0125_messages_block_grammar_trigger.up.sql sha256:07171be3ec41e46379a6c3eee64b65796a7f5e9c60ecbbacd9e0dd1f53698c31
-- replaces: 0125_messages_block_grammar_trigger.up.sql sha256:7e4c67901d42baa63fc671ebb7b4f6286761eb93297f7a0efedbbe4ac53cb229
create trigger messages_block_grammar_owed after insert or update of body on messages
  for each row when (new.issue_key is not null and new.body like '%#b-%')
  execute function block_grammar_owe('message');
