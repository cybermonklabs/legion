-- 0092_refs_excerpts.up.sql
-- replaces: 0092_refs_excerpts.up.sql sha256:d1a3502691fa393dfbed7fe7abc1aafb5c5dad1595650fb4e2f27b2b73e39a2a
-- Stores on each mention a document writes the excerpt GET /api/v1/references answers it with:
-- the id of the block holding the target's first mention (the dashboard's #b-<id> jump) and that
-- block's markdown cut to 480 characters, as of document version excerpt_version. Every version
-- write sets them on every mention of its document in its own transaction (refs.RecordExcerpts),
-- or, when it cannot cut them, clears excerpt_version alone, so a mention whose excerpt_version is
-- null is one the server's reconciliation (docs.Service.RunReferenceExcerptReconciliation) still
-- owes an excerpt: every row this migration finds, each one rebuild-refs inserts, and those. The
-- route never renders a document to cut one (LEGION-531). The three columns are nullable with no
-- default, a catalog change that rewrites no row. refs_excerpt_drift holds exactly the rows the
-- reconciliation owes, so once it has caught up each of its ticks reads an empty index rather than
-- every document's mentions.
--
-- The new columns on `refs` are `excerpt_block_id`, `excerpt_text` and `excerpt_version`. The
-- partial index is for `from_kind = 'artifact'` with null `excerpt_version`. On the 2026-10-10
-- production dump the reconciliation's first pass filled 7,498 mentions of 2,150 documents in 248 s
-- at `GOMAXPROCS=2`.
-- replaces: 0092_refs_excerpts.up.sql sha256:c4bd62c1312998401527e35bacb2b2687a1ba7a75f0d71a254a37c9d23974553
-- replaces: 0092_refs_excerpts.up.sql sha256:54a447e3de256fb9f8c54da26a4de2db906f08e8262b6f440073a68b7b321db3
alter table refs
  add column excerpt_block_id text,
  add column excerpt_text text,
  add column excerpt_version integer;
create index refs_excerpt_drift on refs (from_id) where from_kind = 'artifact' and excerpt_version is null;
