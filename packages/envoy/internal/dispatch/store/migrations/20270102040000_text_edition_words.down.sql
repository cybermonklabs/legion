-- 20270102040000_text_edition_words.down.sql — an operator runs this by hand, before the down files of text_editions. No release
-- asks for it: an image rollback needs no down file.
--
-- It takes the functions away that give the words of an edition, and no stored row changes.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
revoke execute on function public.text_edition_sum(text) from dispatch_app;
drop function if exists public.text_edition_part_words(public.text_editions, integer);
drop function if exists public.text_edition_answered_by(public.text_editions);
drop function if exists public.text_edition_words(public.text_editions);
drop function if exists public.text_edition_ask_sums(text[], text[], text);
drop function if exists public.text_edition_ask_words(text, jsonb, jsonb);
delete from schema_migrations where version = 20270102040000;
