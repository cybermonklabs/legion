-- 20261230200018_comments_search_fastupdate.down.sql
set local lock_timeout = '500ms';

alter index comments_search reset (fastupdate);
delete from public.schema_migrations where version = 20261230200018;
