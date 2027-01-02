-- 20270102043008_item_marks_from_ask_block_state.down.sql — an operator runs this by hand, before the down file of item_marks_in_one_queue. No release
-- asks for it: an image rollback needs no down file.
--
-- A mark in ask_block_state stays there alone again.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists item_marks_from_state on public.ask_block_state;
delete from schema_migrations where version = 20270102043008;
