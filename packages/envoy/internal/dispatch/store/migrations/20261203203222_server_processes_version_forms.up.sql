-- 20261203203222_server_processes_version_forms.up.sql
-- INFRA-7476: highest artifact_versions.text_form each registered server process reads, so a
-- future delta-writing pass knows when every live process in the fleet reads delta rows.
--
-- version_forms 2 is a build that reads delta rows (processes.VersionForms). 0, the default, is a
-- row written by a build before this one, which names its own columns and not this one.
--
-- One column with a constant default: Postgres records the default in the catalog and rewrites no
-- row, so the ALTER takes ACCESS EXCLUSIVE on server_processes only for the catalog write. The
-- release before this one names its columns in every insert and select on the table, so it neither
-- reads nor writes this one and its rows read 0.
alter table server_processes
  add column version_forms integer not null default 0;
