-- replaces: 20261103205038_comments_refs_grammar_trigger.up.sql sha256:a1a972ac150c7936ec33722e1569e086220c5a30a14bc34068fbe3b9e7dfb010
-- replaces: 20261103205038_comments_refs_grammar_trigger.up.sql sha256:df68af8255689eca3e41e4b19824077de006604ac7b2496d7020a07fe20068b9
-- replaces: 20261103205038_comments_refs_grammar_trigger.up.sql sha256:dd5ffa567610056a06f663c0b954980386fcbb800a85d4693fdce4719201c8c5
-- replaces: 20261103205038_comments_refs_grammar_trigger.up.sql sha256:6d40c0ee10e8dac30f95600f7aa9efa97c0c7c91a116ea0851e19d8e75d7a32c
create trigger comments_refs_grammar_owed_insert after insert on comments
  for each row execute function refs_grammar_owe('comment');
create trigger comments_refs_grammar_owed_update
  after update of body, reply_to, anchor, artifact_id, ask_id, issue_key on comments
  for each row when (old.body is distinct from new.body
                     or old.reply_to is distinct from new.reply_to
                     or old.anchor->>'artifact_id' is distinct from new.anchor->>'artifact_id'
                     or old.artifact_id is distinct from new.artifact_id
                     or old.ask_id is distinct from new.ask_id
                     or old.issue_key is distinct from new.issue_key)
  execute function refs_grammar_owe('comment');
