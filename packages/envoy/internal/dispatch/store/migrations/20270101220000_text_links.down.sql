-- 20270101220000_text_links.down.sql — an operator runs this by hand, after the five down files of the
-- triggers and once no process serves a build that copies into text_links. No release asks for it: an
-- image rollback needs no down file.
--
-- It loses no link, because the five old tables have them all. It loses how far the copy is, so the up
-- file starts the copy from the first row.
-- The last statement deletes the version row, so the next boot of a release that carries the file applies
-- it again.
set local lock_timeout = '500ms';
delete from public.table_copy_open where copy = 'text_links';
delete from public.table_copies where copy = 'text_links';
drop function if exists public.text_links_follow_row();
drop function if exists public.text_links_changed();
drop function if exists public.text_links_follow(text, uuid, boolean);
drop function if exists public.text_links_large(text, uuid);
drop table if exists public.text_links;
delete from schema_migrations where version = 20270101220000;
