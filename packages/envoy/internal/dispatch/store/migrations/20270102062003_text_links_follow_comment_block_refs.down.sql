-- 20270102062003_text_links_follow_comment_block_refs.down.sql — an operator runs this by hand, before 20270102062000_text_links.down.sql. No
-- release asks for it: an image rollback needs no down file.
--
-- A write of comment_block_refs after this leaves text_links as it is, so the copy has to start anew once the
-- triggers are back.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists text_links_follow_insert on public.comment_block_refs;
drop trigger if exists text_links_follow_update on public.comment_block_refs;
drop trigger if exists text_links_follow_delete on public.comment_block_refs;
delete from schema_migrations where version = 20270102062003;
