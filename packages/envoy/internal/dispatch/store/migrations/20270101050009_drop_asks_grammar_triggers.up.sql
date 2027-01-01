-- 20270101050009_drop_asks_grammar_triggers.up.sql — an ask is owed in refs_forms_owed alone.
--
-- asks_refs_forms_owed_insert and asks_refs_forms_owed_update owe it there at each write that changes what
-- it can link to. asks_block_grammar_owed also owed it at an update that left its question as it was,
-- after which a second read finds the same links. No trigger calls the two functions after this file.
-- asks_refs_grammar_scope_insert and asks_refs_grammar_scope_update stay: they owe the scope of the ask's
-- document.
--
-- Each write of asks waits behind this file's lock, so one try waits half a second at most. The runner
-- tries again after a pause.
set local lock_timeout = '500ms';
drop trigger asks_block_grammar_owed on asks;
drop trigger asks_refs_grammar_owed_insert on asks;
drop trigger asks_refs_grammar_owed_update on asks;
-- squawk-ignore ban-drop-function
drop function refs_grammar_owe();
-- squawk-ignore ban-drop-function
drop function block_grammar_owe();
