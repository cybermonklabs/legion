-- Drops the sections. 20270102040502 refuses while a version is folded, so run its down file first.
set local lock_timeout = '500ms';
lock table public.artifacts in share row exclusive mode nowait;
drop table public.artifact_version_folds, public.artifact_version_sections;
drop function public.artifact_version_sections_row_security_stamp();
delete from public.key_fills where table_name = 'artifact_version_sections';
delete from schema_migrations where version = 20270102040501;
