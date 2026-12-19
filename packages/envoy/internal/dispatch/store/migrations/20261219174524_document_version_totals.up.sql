-- 20261219174524_document_version_totals.up.sql
--
-- The parser totals of each stored rendering of a document: what the records of every top-level
-- block of that markdown sum to and count (pmdoc.DocumentTotals), so an agent edit of that
-- rendering takes its verdicts over the whole document - the growth weigh, the read-back's padding
-- budget, the stored verdict's guard, the task counts - from them, plus the blocks it touches, and
-- never measures a block it does not touch (INFRA-7430 R1). The version an edit writes stores the
-- totals of its new rendering: the totals it started from, less the blocks it replaced, plus the
-- blocks it rendered (docs.storeVersionTotals).
--   artifact_id      the document.
--   markdown_sha256  the SHA-256 of the rendering's markdown, lowercase hex: the key an edit reads
--                    under, matching the rendering it holds, which may be a version's or a room's.
--   version          the number of the version whose write stored the row.
--   totals           the pmdoc.DocumentTotals, as JSON.
--   written_at       the start of the transaction that wrote the row (now()).
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). A rendering with no row is measured once by the edit that meets it, which stores
-- what it measured, so the table needs no backfill. Rolling back past it is an image rollback
-- alone: an earlier build ignores the table.
create table document_version_totals (
    artifact_id uuid not null references artifacts (id) on delete cascade,
    markdown_sha256 text not null,
    -- version holds an artifact_versions number, which is integer.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    totals jsonb not null,
    written_at timestamptz not null default now(),
    primary key (artifact_id, markdown_sha256)
);
