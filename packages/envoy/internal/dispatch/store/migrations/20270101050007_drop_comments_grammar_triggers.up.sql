-- 20270101050007_drop_comments_grammar_triggers.up.sql — a comment is owed in refs_forms_owed alone.
--
-- comments_refs_forms_owed_insert and comments_refs_forms_owed_update owe it there at each write that
-- changes what it can link to. comments_block_grammar_owed also owed it at an update that left its text as
-- it was, after which a second read finds the same links.
--
-- Each write of comments waits behind this file's lock, so one try waits half a second at most. The runner
-- tries again after a pause.
set local lock_timeout = '500ms';
drop trigger comments_block_grammar_owed on comments;
drop trigger comments_refs_grammar_owed_insert on comments;
drop trigger comments_refs_grammar_owed_update on comments;
