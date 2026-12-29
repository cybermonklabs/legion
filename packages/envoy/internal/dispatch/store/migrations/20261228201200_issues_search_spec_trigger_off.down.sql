-- Run this before a release that reads issues.search for its searches serves again. It gives the
-- trigger's function its work back and builds issues.search for each issue whose primary document has a
-- version from the time the function did nothing. No person has to build anything after it.
--
-- A release that carries this migration applies it again when it next runs its migrations: by its
-- migrate command, by a maintenance command that migrates first, and at a start unless
-- DISPATCH_MIGRATE_STEP is on. A release that reads issues.search then finds no issue by a word that
-- only a later version holds, and reports no error. Once none of these can happen, look for version
-- 20261228201200 in schema_migrations: if it is there, run this file again, which also builds the
-- versions written since.
--
-- Every write of a document version waits until this file commits, so that none is written after the
-- build has read its issue and before the function works again. The file builds the words of each such
-- document once, so that wait grows with the number and the length of the documents edited since.
--
-- created_at is the start of the transaction that wrote the version, and a write that began before the
-- up file could commit after it. The hour covers such a write. Without the migration's version row,
-- every issue is built.
--
-- A writer that holds an issue's row while it waits to write a version closes a cycle with this file.
-- As a rule lock_timeout ends this file's wait first, and the file changes nothing: run it again. A
-- wait has one deadlock check, deadlock_timeout (1 s) after it began. If the writer's falls inside this
-- file's half second, PostgreSQL ends the writer's statement (40P01) and this file goes on.
set local lock_timeout = '500ms';

lock table artifact_versions in share row exclusive mode;

create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
      and (v.markdown is not null
           or exists (select 1 from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
  ) then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;

update issues i
   set search = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
  from artifacts a
  cross join lateral (
    select v.created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) newest
 where a.issue_key = i.key and a.is_primary
   and newest.created_at >= coalesce(
         (select m.applied_at - interval '1 hour' from schema_migrations m where m.version = 20261228201200), '-infinity');

delete from schema_migrations where version = 20261228201200;
