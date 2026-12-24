-- 20261223050719_document_version_totals.up.sql
--
-- The parser totals of each stored rendering of a document: what the records of every top-level
-- block of that markdown sum to and count (pmdoc.DocumentTotals). An agent edit of that rendering
-- takes its verdicts over the whole document - the growth weigh, the read-back's padding budget,
-- the stored verdict's guard, the task counts - from them, plus the blocks it touches, and never
-- measures a block it does not touch. The version an edit writes stores the totals of its new
-- rendering: the totals it started from, less the blocks it replaced, plus the blocks it rendered
-- (docs.storeVersionTotals); every other version's write, and the block-index pass of a version,
-- measures them (docs.recordVersionTotals).
--   artifact_id       the document.
--   markdown_sha256   the SHA-256 of the rendering's markdown, lowercase hex: the key an edit reads
--                     under, matching the rendering it holds, which may be a version's or a room's.
--   schema_version    the schema version of the build that measured the totals (pmdoc.SchemaVersion),
--                     which says which elements it may not create: the totals count those.
--   renderer_version  the renderer version of that build (pmdoc.RendererVersion). A build reads
--                     only the totals its own schema and renderer measured.
--   version           the number of the version whose write stored the row.
--   totals            the pmdoc.DocumentTotals, as JSON.
--   written_at        the start of the transaction that wrote the row (now()).
--
-- The totals are part of a document's block index: a version with none owes its block index, so
-- the edit that meets one indexes it as an owed index does. The block-index reconciliation records
-- the totals of each document whose versions were written before this table existed, outside any
-- migration (docs.backfillVersionTotals), so this migration writes no row.
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). Rolling back past it is an image rollback alone: an earlier build ignores the
-- table.
create table document_version_totals (
    artifact_id uuid not null references artifacts (id) on delete cascade,
    markdown_sha256 text not null,
    -- The two versions and version hold small integers, as the columns they mirror do.
    -- squawk-ignore prefer-bigint-over-int
    schema_version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    totals jsonb not null,
    written_at timestamptz not null default now(),
    primary key (artifact_id, markdown_sha256, schema_version, renderer_version)
);
