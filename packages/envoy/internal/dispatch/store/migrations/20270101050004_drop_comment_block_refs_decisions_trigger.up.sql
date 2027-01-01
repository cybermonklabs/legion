-- 20270101050004_drop_comment_block_refs_decisions_trigger.up.sql — a link to a retired
-- decisions document no longer owes its text a second read.
--
-- The trigger filled refs_decisions_forms_owed for the release that still linked to that document. Each
-- build that can serve beside this one links as this one does, so a second read changes nothing.
--
-- The function refs_decisions_forms_owe_inserted_comment_block_refs stays until its table goes. It has
-- the longest name in sqlfunctions_generated.go, and gofmt aligns each line of that list to it, so a change
-- without the name conflicts with each change that adds a function.
--
-- Each write of comment_block_refs waits behind this file's lock, so one try waits half a second at most. The runner
-- tries again after a pause.
set local lock_timeout = '500ms';
drop trigger comment_block_refs_decisions_forms_owed_insert on comment_block_refs;
