-- 20270102062103_text_editions_follow_ask_block_state.down.sql — an operator runs this by hand, before
-- 20270102062100_text_editions.down.sql. No release asks for it: an image rollback needs no down file.
--
-- A write of ask_block_state after this leaves text_editions as it is, so the copy has to start anew once the
-- trigger is back.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists text_editions_follow on public.ask_block_state;
drop trigger if exists text_editions_changed on public.ask_block_state;
delete from schema_migrations where version = 20270102062103;
