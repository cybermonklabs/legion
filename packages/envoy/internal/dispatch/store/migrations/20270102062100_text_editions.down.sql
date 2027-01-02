-- 20270102062100_text_editions.down.sql — an operator runs this by hand, after the down files of the
-- triggers and of the keys, and once no process serves a build that copies into text_editions. No release
-- asks for it: an image rollback needs no down file.
--
-- It loses no word, because the old tables have them all. It loses how far the copy is, so the up file
-- starts the copy from the first text.
-- The last statement deletes the version row, so the next boot of a release that carries the file applies
-- it again.
set local lock_timeout = '500ms';
delete from public.table_copy_open where copy = 'text_editions';
delete from public.table_copies where copy = 'text_editions';
drop function if exists public.text_editions_follow_ask_row();
drop function if exists public.text_editions_follow_comment_row();
drop function if exists public.text_editions_follow_once(text, uuid);
drop function if exists public.text_editions_mark(text, uuid, text, text);
drop function if exists public.text_editions_changed();
drop function if exists public.text_editions_follow(text, uuid, boolean);
drop function if exists public.text_editions_follow_ask(uuid, boolean);
drop function if exists public.text_editions_ask_parts(uuid, integer, text[]);
drop function if exists public.text_editions_ask_event(jsonb);
drop function if exists public.text_editions_follow_comment(uuid);
drop function if exists public.text_editions_comment_parts(uuid, text, integer, public.text_editions);
drop table if exists public.text_editions;
drop function if exists public.text_edition_sum(text);
delete from schema_migrations where version = 20270102062100;
