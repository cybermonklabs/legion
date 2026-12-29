-- replaces: 20261103205040_messages_refs_grammar_trigger.up.sql sha256:e9b2f8c36a8156a0ed0ddb36cf649c4af172b640a8a03b0a605e91853e6fe027
-- replaces: 20261103205040_messages_refs_grammar_trigger.up.sql sha256:53d89d2a5372a13913428cc58ea5bd40d055c23c8e7dcce01c72de8d5f5ecd9d
-- replaces: 20261103205040_messages_refs_grammar_trigger.up.sql sha256:584924111525909470341320c56b97270d73df505315723508e9c073a96529d1
create trigger messages_refs_grammar_owed after insert or update of body on messages
  for each row when (new.issue_key is not null) execute function refs_grammar_owe('message');
