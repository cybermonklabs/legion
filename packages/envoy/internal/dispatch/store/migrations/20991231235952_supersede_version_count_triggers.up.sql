-- pgmigrate:supersedes 20261203071001_artifact_versions_version_count_triggers.up.sql sha256:9f1df6408f8d6694176ca9b440770198d3cf94887cc820c9c3e0275db3f536c3
set local lock_timeout = '500ms';
create or replace trigger artifact_versions_version_count_insert
  after insert on public.artifact_versions
  referencing new table as new_rows
  for each statement
  execute function public.artifact_versions_version_count();
create or replace trigger artifact_versions_version_count_delete
  after delete on public.artifact_versions
  referencing old table as old_rows
  for each statement
  execute function public.artifact_versions_version_count();
