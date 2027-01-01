-- 20270101050006_drop_message_block_refs_decisions_trigger.up.sql — a link to a retired
-- decisions document no longer owes its text a second read.
--
-- The trigger filled refs_decisions_forms_owed for the release that still linked to that document. Each
-- build that can serve beside this one links as this one does, so a second read changes nothing.
set local lock_timeout = '3s';
drop trigger message_block_refs_decisions_forms_owed_insert on message_block_refs;
-- squawk-ignore ban-drop-function
drop function refs_decisions_forms_owe_inserted_message_block_refs();
