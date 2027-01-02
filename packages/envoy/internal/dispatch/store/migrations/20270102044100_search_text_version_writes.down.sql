-- 20270102044100_search_text_version_writes.down.sql — an operator runs this by hand, once no server of its release runs.
-- No release asks for it: an image rollback needs no down file.
--
-- It takes the two functions away that write a row of search_text_versions, and no stored row changes.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop function if exists public.search_text_version_rewrite(text, text, integer, text, text, tsvector);
drop function if exists public.search_text_version_add(text, text, text, text, bigint, integer, timestamptz, text, text, uuid, integer, tsvector, boolean);
delete from schema_migrations where version = 20270102044100;
