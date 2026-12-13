-- 20261213072232_artifact_version_deletions.up.sql
--
-- A person or an agent deletes an uploaded file or image of an issue or a project, or one earlier
-- version of it (DELETE /api/v1/artifacts/{id}, DELETE /api/v1/artifacts/{id}/versions/{number},
-- and their /api/v2 rows), and each version deleted keeps its row of artifact_versions as a
-- tombstone: its number, its size and its type stay, and its bytes and their hash go. The schema
-- has no room for the mark of a version today: no build before this one deletes a version.
--
-- The mark is a table of its own, keyed by the version, and no column of artifact_versions: an
-- added column or check takes ACCESS EXCLUSIVE on artifact_versions for its catalog write, behind
-- every long read of a version and in front of every read after it, and artifact_versions is on
-- the list of tables that long reads hold, on which store's
-- TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation refuses that lock.
-- artifact_deletions (20261210055750) keeps a document's mark out of artifacts for the same reason.
--
-- artifact_version_deletions holds one row for each version a delete took:
--
--   version_id   the version's artifact_versions row, whose delete takes this row with it. The key
--                keeps one mark for each version, and no statement clears a mark: a deleted version
--                stays deleted, and an upload under its file's name adds the next version, live.
--   deleted_at   when the delete took the version, its transaction's now().
--   deleted_by   the actor that deleted the version, in the jsonb every other actor column of
--                this schema holds (artifact_deletions.deleted_by, comments.deleted_by).
--
-- A version is deleted while this table holds its row; a version with no row reads live, which is
-- how every version stored before this migration reads. A file is deleted while its newest version
-- is, and the file's mark is that version's: no delete of a file writes artifact_deletions, which
-- marks a deleted document alone. The delete clears the version's content and sha256 and inserts
-- its row here in one statement, so no snapshot sees a mark beside bytes or a hash.
--
-- artifact_versions_deletion_holds_no_bytes, a row trigger before each update that names content
-- or sha256 and leaves either set, refuses with SQLSTATE 23514 (check_violation) a write of bytes
-- or a hash into a version this table marks, whichever build sends it. An earlier build's
-- `backfill-files --restore` writes `update artifact_versions set content = $2 where id = $1 and
-- content is null` with bytes it read before this build deleted the row; the delete's update holds
-- the row until its commit, so the restore's update then reads the committed mark in its trigger
-- and stops at that row with nothing written. This build's restore writes only into a row that
-- still holds the hash it read (files.RestoreRows), and a marked row holds none, so the trigger
-- never refuses it. The update the delete itself makes sets both columns null, which the trigger's
-- WHEN clause passes over without reading this table.
--
-- Locks. create table writes the catalog, and its foreign key takes SHARE ROW EXCLUSIVE on
-- artifact_versions; create trigger takes the same mode on artifact_versions. That mode waits for
-- the writers of artifact_versions in flight and for no read, and holds the writers that come
-- meanwhile until the migration's transaction commits, bounded by the runner's lock_timeout. No row
-- of artifact_versions is read or rewritten, and create function writes the catalog alone.
--
-- The roll. The release before this one names no artifact_version_deletions table, so it serves
-- beside this one while the release rolls. It reads a version this release deleted as live, with no
-- bytes and no hash to serve; its upload under a deleted file's name adds the file's next version;
-- and its restore of a deleted version is refused by the trigger (cmd/dispatch/README.md, "Database
-- migrations" and "Two builds at once"). An image rollback leaves the table and the trigger behind,
-- and the trigger keeps refusing a write of bytes into a version this release deleted.
create table artifact_version_deletions (
    version_id uuid primary key references artifact_versions (id) on delete cascade,
    deleted_at timestamptz not null,
    deleted_by jsonb not null
);

create function artifact_versions_deletion_holds_no_bytes() returns trigger language plpgsql as $$
begin
  if exists (select from artifact_version_deletions d where d.version_id = new.id) then
    raise exception 'version % of artifact % is deleted: it holds no bytes and no hash', new.number, new.artifact_id
      using errcode = 'check_violation', constraint = 'artifact_versions_deletion_holds_no_bytes';
  end if;
  return new;
end $$;

create trigger artifact_versions_deletion_holds_no_bytes before update of content, sha256 on artifact_versions
  for each row when (new.content is not null or new.sha256 is not null)
  execute function artifact_versions_deletion_holds_no_bytes();
