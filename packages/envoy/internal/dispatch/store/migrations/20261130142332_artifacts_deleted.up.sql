-- 20261130142332_artifacts_deleted.up.sql
--
-- A document of an issue or a project is deleted and restored, and its rows stay: its versions,
-- its comments, its asks, its reviews and its links are kept, and the document is marked deleted
-- with who deleted it and when (DELETE /api/v1/artifacts/{id}, POST
-- /api/v1/artifacts/{id}/restores, and their /api/v2 rows). The schema has no room for the mark
-- today: the removal of an untouched document that came before this deleted the row.
--
-- artifacts.deleted_at and artifacts.deleted_by are plain nullable adds with no default, as
-- comments.deleted_at and comments.deleted_by are (20261110224508_post_corrections): a catalog
-- change that reads and rewrites no row, so every document stored before this migration reads
-- live. deleted_by is the actor that deleted the document, in the jsonb every other actor column
-- of this schema holds (artifacts.created_by, comments.deleted_by). A restore sets both back to
-- null.
--
-- artifacts_deleted_together holds the two columns to one another: a document is deleted with
-- both set, and live with neither. It is added `not valid`, which records the constraint and
-- tests no existing row, so Postgres holds every insert and update from this migration on to it
-- and the census admits the statement as a catalog change (pgmigrate's catalogOnlyAlterTable).
-- It is not validated here: VALIDATE CONSTRAINT scans artifacts, and the census sizes a table a
-- scan touches against its 1 GiB limit (pgmigrate.CensusTableLimit), a size this migration
-- cannot know production's artifacts to be within. No stored row can break it, since both
-- columns are added null in the same statement.
--
-- The statement takes ACCESS EXCLUSIVE on artifacts for the moment its catalog rows are written,
-- bounded by the runner's lock_timeout. The release before this one names neither column in any
-- statement, reads and writes artifacts with both null or set, and every statement it sends to
-- artifacts goes on working, so the deploy is a rolling one (cmd/dispatch/README.md, "Database
-- migrations").
alter table artifacts
    add column deleted_at timestamptz,
    add column deleted_by jsonb,
    add constraint artifacts_deleted_together check ((deleted_at is null) = (deleted_by is null)) not valid;
