-- Run this before a release that reads issues.search for its searches serves again. It gives the
-- trigger's function its work back and checks every issue's current primary document, updating
-- issues.search only where its stored vector differs. No person has to build anything after it.
--
-- A release that carries this migration applies it again when it next runs its migrations: by its
-- migrate command, by a maintenance command that migrates first, and at a start unless
-- DISPATCH_MIGRATE_STEP is on. A release that reads issues.search can then miss words written while
-- the function does nothing, without reporting an error. Once none of these migration runs can
-- happen, look for version 20261228201200 in schema_migrations: if it is there, run this file again
-- to check the current primary documents.
--
-- The table lock waits for active version writers and holds back later version writes until this
-- file commits, so none is missed between the check and the function working again. Under this
-- lock the file checks all primary documents, including versions imported with historical
-- created_at dates. The wait grows with the number and length of all primary documents, even
-- those whose stored search vectors are already current.
--
-- A writer that holds an issue's row while it waits to write a version can close a cycle with this
-- file. lock_timeout usually ends this file's wait first, and the file changes nothing: run it again.
-- PostgreSQL can instead detect the deadlock in the writer first and end its statement (40P01),
-- allowing this file to continue.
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
 where a.issue_key = i.key and a.is_primary
   and i.search is distinct from issue_search_vector(i.key, i.title, issue_embedding_spec(i.key));

delete from schema_migrations where version = 20261228201200;
