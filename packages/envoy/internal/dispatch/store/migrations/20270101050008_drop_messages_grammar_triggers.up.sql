-- 20270101050008_drop_messages_grammar_triggers.up.sql — a message is owed in refs_forms_owed alone.
--
-- messages_refs_forms_owed owes it there at each write at which these two triggers owed it in
-- refs_grammar_owed and block_grammar_owed.
set local lock_timeout = '3s';
drop trigger messages_block_grammar_owed on messages;
drop trigger messages_refs_grammar_owed on messages;
