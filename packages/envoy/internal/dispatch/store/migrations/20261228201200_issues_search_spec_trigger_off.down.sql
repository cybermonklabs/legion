-- Run this before a release that reads issues.search for its searches serves again. It turns the
-- trigger on and builds issues.search for each issue whose primary document has a version from the time
-- the trigger was off. No person has to build anything after it.
--
-- Every write of a document version waits until this file commits. It builds the words of each such
-- document once, so that wait grows with the number and the length of the documents edited since.
--
-- created_at is the start of the transaction that wrote the version, and a write that began before the
-- trigger went off could commit after it. The hour covers such a write. Without the migration's version
-- row, every issue is built.
--
-- A writer that holds an issue's row while it waits to write a version closes a cycle with this file.
-- lock_timeout is below deadlock_timeout, so this file gives up first and changes nothing: run it again.
set local lock_timeout = '500ms';

alter table artifact_versions enable trigger artifact_versions_issues_search;

update issues i
   set search = issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
  from artifacts a
  cross join lateral (
    select v.created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) newest
 where a.issue_key = i.key and a.is_primary
   and newest.created_at >= coalesce(
         (select m.applied_at - interval '1 hour' from schema_migrations m where m.version = 20261228201200), '-infinity');

delete from schema_migrations where version = 20261228201200;
