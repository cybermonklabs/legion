-- 20270101050008_drop_messages_grammar_triggers.up.sql — a message is owed in refs_forms_owed alone.
--
-- messages_refs_forms_owed owes it there at each write at which these two triggers owed it in
-- refs_grammar_owed and block_grammar_owed.
--
-- Each write of messages waits behind this file's lock, so one try waits half a second at most. The runner
-- tries again after a pause.
set local lock_timeout = '500ms';
drop trigger messages_block_grammar_owed on messages;
drop trigger messages_refs_grammar_owed on messages;
