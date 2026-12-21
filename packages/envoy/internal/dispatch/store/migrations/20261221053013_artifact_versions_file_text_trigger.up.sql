-- 20261221053013_artifact_versions_file_text_trigger.up.sql
--
-- Owes 20261221053011's file_text the text of each new version of a file, and of the latest
-- version of each file stored before this migration.
--
-- artifact_versions_file_text runs after each insert into artifact_versions of a version with no
-- markdown (a file's or an image's; its WHEN clause), and for an artifact of kind file that an
-- issue or a project owns (session_id null, artifacts_one_owner of migration 0071) it upserts the
-- row (artifact_id, the version's number, 'pending', no text, no claim, no failed read, owed now), but only where
-- the version is at least the one the row holds, so a version that comes late never takes a row
-- back to an older one. A file an agent session owns gets no row: search reads the files of issues
-- and projects alone (INFRA-9261's decision d-scope). It fires for an upload from either build of
-- a roll: the release before this one inserts a version and writes no file text, and the extractor
-- (store.ExtractFileTexts) writes it within a second or so; this release's upload writes the text
-- after the insert, in the same transaction (api's storeArtifact). The new row clears the text of
-- the version before, so search stops reading it when the row is next read, whether or not the
-- new version is text.
--
-- Then the migration owes the latest version of each file stored before it: one pending row for
-- each artifact of kind file that an issue or a project owns and that has a version, owed at the
-- time that version was created (artifact_versions.created_at), which the extractor reads as it
-- reads any other. It claims the rows owed latest first, so the files stored before this migration
-- are read newest first, and every version inserted while it reads them, owed at its insert, comes
-- before them all. The insert comes after the trigger in this one transaction, so a version
-- committed before the trigger's lock was granted is the insert's to read, and every version after
-- it the trigger's.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_versions, which waits for the
-- version writes in flight and holds every later one until this transaction commits. The insert
-- reads the artifacts of kind file, and each one's latest version is one probe of
-- artifact_versions' unique (artifact_id, number) index, read backward, so it reads no other
-- version while the version writes wait. Its foreign key takes a key share of each file's
-- artifacts row, which no write of an artifact's columns waits on; but a writer that holds such a
-- row's lock for update while it waits to insert a version closes a cycle with this transaction.
-- So lock_timeout is half
-- a second here, below deadlock_timeout: this migration gives up first, with 55P03 and having
-- applied nothing, and the runner applies it again (20261201082432_search_items_queue's header).
--
-- The way back is an image rollback alone: the release before neither reads file_text nor writes
-- it, and the trigger then owes rows that nothing reads. To drop it by hand:
--   drop trigger artifact_versions_file_text on artifact_versions;
--   drop function artifact_versions_file_text();
--   delete from schema_migrations where version = 20261221053013;
set local lock_timeout = '500ms';

create function artifact_versions_file_text() returns trigger language plpgsql as $$
begin
  if exists (select from artifacts a where a.id = new.artifact_id and a.kind = 'file' and a.session_id is null) then
    insert into file_text as f (artifact_id, number, state, text, owed_at, claimed_at, failures)
    values (new.artifact_id, new.number, 'pending', null, now(), null, 0)
    on conflict (artifact_id) do update
      set number = excluded.number, state = 'pending', text = null, owed_at = excluded.owed_at, claimed_at = null, failures = 0
      where f.number <= excluded.number;
  end if;
  return null;
end $$;

create trigger artifact_versions_file_text after insert on artifact_versions
  for each row when (new.markdown is null) execute function artifact_versions_file_text();

insert into file_text (artifact_id, number, state, owed_at)
select a.id, latest.number, 'pending', latest.created_at
  from artifacts a
  cross join lateral (
    select v.number, v.created_at
      from artifact_versions v
     where v.artifact_id = a.id
     order by v.number desc
     limit 1) latest
 where a.kind = 'file' and a.session_id is null;
