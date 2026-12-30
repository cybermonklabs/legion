-- replaces: 20261103205039_asks_refs_grammar_trigger.up.sql sha256:8193f3bc1eb114d1dfa583c5703046d50f4cc07b272e1fdc33bd66a2f2a40871
-- replaces: 20261103205039_asks_refs_grammar_trigger.up.sql sha256:412afd1c0cf016dc859814971a1af9e97bb9abcab712abaf5e56e710609a37b1
-- replaces: 20261103205039_asks_refs_grammar_trigger.up.sql sha256:d1429be2f3b1072676ee9e895168772916dcae9cea7dc0365dfc378e266785be
-- replaces: 20261103205039_asks_refs_grammar_trigger.up.sql sha256:a53bcd9cfaf08787ead06272a8cfc1a1146050b6ac9fe8e22ace13523bf87ddb
create trigger asks_refs_grammar_owed_insert after insert on asks
  for each row execute function refs_grammar_owe('ask');
create trigger asks_refs_grammar_owed_update
  after update of question, anchor, block_artifact_id, artifact_id, issue_key on asks
  for each row when (old.question is distinct from new.question
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.block_artifact_id is distinct from new.block_artifact_id
                     or old.artifact_id is distinct from new.artifact_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_grammar_owe('ask');
create trigger asks_refs_grammar_scope_insert after insert on asks
  for each row when (new.block_artifact_id is not null) execute function refs_grammar_owe_ask_scope();
create trigger asks_refs_grammar_scope_update after update of block_id, block_artifact_id on asks
  for each row when (old.block_id is distinct from new.block_id
                     or old.block_artifact_id is distinct from new.block_artifact_id)
  execute function refs_grammar_owe_ask_scope();
