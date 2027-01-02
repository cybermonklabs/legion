-- Drops the sections. Run the down files of 20270102040503 and 20270102040502 first, in this order. Without the first, a
-- document that moves fails on a table that is gone, and both refuse while a version is folded.
set local lock_timeout = '500ms';
lock table public.artifacts in share row exclusive mode nowait;
drop table public.artifact_version_folds, public.artifact_version_sections;
drop function public.artifact_version_sections_row_security_stamp();
delete from public.key_fills where table_name = 'artifact_version_sections';
delete from schema_migrations where version = 20270102040501;
