-- 20261201174845_artifact_versions_deleted.up.sql
--
-- A person or an agent deletes an uploaded file or image of an issue or a project, or one earlier
-- version of it (DELETE /api/v1/artifacts/{id}, DELETE /api/v1/artifacts/{id}/versions/{number},
-- and their /api/v2 rows), and each version deleted keeps its row as a tombstone: its number, its
-- size and its type stay, and its bytes and their hash go. The schema has no room for the mark of
-- a version today: no build before this one deletes a version.
--
-- artifact_versions.deleted_at and artifact_versions.deleted_by are plain nullable adds with no
-- default, as artifacts.deleted_at and artifacts.deleted_by are (20261130142332_artifacts_deleted):
-- a catalog change that reads and rewrites no row, so every version stored before this migration
-- reads live. deleted_by is the actor that deleted the version, in the jsonb every other actor
-- column of this schema holds (artifacts.deleted_by, comments.deleted_by). A file is deleted when
-- its newest version is, and the file's mark is that version's: no write of a file's delete sets
-- artifacts.deleted_at, which marks a deleted document alone. An upload under a deleted file's
-- name adds its next version, live, and the deleted versions stay deleted.
--
-- Two checks, each added `not valid`, which records the constraint and tests no existing row, so
-- Postgres holds every insert and update from this migration on to it and the census admits the
-- statement as a catalog change (pgmigrate's catalogOnlyAlterTable):
--
--   - artifact_versions_deleted_together holds the two columns to one another: a version is
--     deleted with both set, and live with neither.
--   - artifact_versions_deleted_holds_no_bytes holds a deleted version to no bytes and no hash:
--     content and sha256 are null on a row whose deleted_at is set. The tombstone's write clears
--     both in the statement that sets the mark. The check refuses a write of bytes or of a hash
--     into a deleted row from any build (SQLSTATE 23514): an earlier build's
--     `backfill-files --restore` that read a row's object before this build deleted the row stops
--     at that row with this refusal and writes no byte into it, and this build's restore writes
--     only into a row that still holds the hash it read (files.RestoreRows), so the check never
--     refuses it.
--
-- Neither is validated here: VALIDATE CONSTRAINT scans artifact_versions, 5.2 GiB with its indexes
-- and TOAST (cmd/dispatch/README.md), and the census sizes a table a scan touches against its
-- 1 GiB limit (pgmigrate.CensusTableLimit). No stored row can break either, since both columns are
-- added null in the same statement.
--
-- The statement takes ACCESS EXCLUSIVE on artifact_versions for the moment its catalog rows are
-- written, bounded by the runner's lock_timeout: a version's write and a version's read wait for
-- that moment. The release before this one names neither column in any statement and deletes no
-- version, so every row it writes meets both checks, and every statement it sends to
-- artifact_versions goes on working but a write of bytes into a row this build deleted, the write
-- the second check is for. So the deploy is a rolling one (cmd/dispatch/README.md, "Database
-- migrations").
alter table artifact_versions
    add column deleted_at timestamptz,
    add column deleted_by jsonb,
    add constraint artifact_versions_deleted_together check ((deleted_at is null) = (deleted_by is null)) not valid,
    add constraint artifact_versions_deleted_holds_no_bytes check (deleted_at is null or (content is null and sha256 is null)) not valid;
