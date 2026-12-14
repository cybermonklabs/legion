-- 20261214161734_artifact_version_producer_profiles.up.sql
--
-- What produced a document version's Markdown, written with the version, so a reader of that
-- stored version reads a U+FEFF it starts with as its producer wrote it: as content where a
-- literal writer rendered a tree of its own, and as a byte order mark everywhere else
-- (docs.StoredProducerProfile, pmdoc.StoredMarkMode). renderer_version
-- (20261103085452_artifact_versions_render_stamp) cannot say so alone: it names no entry, an
-- upload of a person's whole text and a writer's own rendering of a tree stamp alike, and it binds
-- nothing to the bytes the row holds now.
--
-- artifact_version_producer_profiles holds at most one row for each version:
--
--   artifact_id, version  the version, artifact_versions' (artifact_id, number), whose delete
--                         takes this row with it.
--   renderer              the renderer revision that produced the version's Markdown.
--   entry                 how that Markdown entered the store (docs.Entries): native, a
--                         writer's own rendering of the tree it holds; upload, a person's whole
--                         text, whose leading U+FEFF the upload's parse dropped; rebuild,
--                         settlement and decision_restore, the rendering a rebuild, a settlement
--                         or the decisions step's restore wrote of its tree.
--   markdown_sha256       the SHA-256 of the Markdown the version stores. A row whose digest is
--                         not the stored bytes' is no producer of them, and a reader reads the
--                         version by its renderer_version instead.
--   witness_renderer,     a comparison witness of the version: the renderer revision of another
--   witness_length,       output profile and the length and SHA-256 of the exact bytes it renders
--   witness_sha256        of the same tree. No writer of this release writes one, so all three
--                         are null.
--
-- The writer inserts the row in the statement that inserts the version (docs' versionInsert), so
-- no snapshot sees the version without it, wherever its writer holds the tree it rendered. A
-- version stored before this migration, one a release before this one writes beside it, a version
-- whose writer holds no such tree, and a file version have no row, and each is read by its own
-- columns.
--
-- Locks. create table writes the catalog, and its foreign key takes SHARE ROW EXCLUSIVE on
-- artifact_versions, which waits for the writers of artifact_versions that are in flight and for
-- no read, until the migration's transaction commits, bounded by the runner's lock_timeout; a
-- writer of artifact_versions that comes meanwhile waits for that commit. No row is read or
-- rewritten.
--
-- it serves beside this one, and the versions it writes have no row, which this release reads by
-- their renderer_version, as it reads every version stored before this migration. Its delete of a
-- document's versions takes their rows with them through the cascade. An image rollback leaves
-- the table behind, which the release before does not read.
create table artifact_version_producer_profiles (
    artifact_id uuid not null,
    -- artifact_versions.number is an integer, which the foreign key matches.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    -- pmdoc.RendererVersion and the revisions before it are small integers.
    -- squawk-ignore prefer-bigint-over-int
    renderer integer not null,
    entry text not null,
    markdown_sha256 bytea not null,
    -- squawk-ignore prefer-bigint-over-int
    witness_renderer integer,
    -- A rendering's length in bytes, which pmdoc.MaxDocumentBytes bounds far below an integer's.
    -- squawk-ignore prefer-bigint-over-int
    witness_length integer,
    witness_sha256 bytea,
    primary key (artifact_id, version),
    foreign key (artifact_id, version) references artifact_versions (artifact_id, number) on delete cascade,
    constraint artifact_version_producer_profiles_entry_check
        check (entry in ('native', 'upload', 'rebuild', 'settlement', 'decision_restore'))
);
