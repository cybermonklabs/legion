-- 20270102062104_text_editions_follow_post_body_history.down.sql — an operator runs this by hand, before
-- 20270102062100_text_editions.down.sql. No release asks for it: an image rollback needs no down file.
--
-- A write of post_body_history after this leaves text_editions as it is, so the copy has to start anew once the
-- trigger is back.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists text_editions_follow on public.post_body_history;
drop trigger if exists text_editions_changed on public.post_body_history;
delete from schema_migrations where version = 20270102062104;
