-- 0092_refs_excerpts.up.sql
-- replaces: 0092_refs_excerpts.up.sql sha256:d1a3502691fa393dfbed7fe7abc1aafb5c5dad1595650fb4e2f27b2b73e39a2a
-- Stores on each mention a document writes the excerpt GET /api/v1/references answers it with:
-- the id of the block holding the target's first mention (the dashboard's #b-<id> jump) and that
-- block's markdown cut to 480 characters, as of document version excerpt_version. A version write
-- that can cut them records them on the mentions of its document in its own transaction
-- (refs.QueueRecordExcerpts, queued on the write's batch); refs.RecordExcerpts is the
-- reconciliation's recorder.
-- One that cannot cut them owes the document's excerpts whole, in one row of reference_excerpt_owed
-- (refs.OweExcerpts). It also sets each mention's excerpt_version null (refs.ClearExcerpts), but
-- only while a live server process registers no row in server_process_excerpts_owed_by_document
-- (processes.ExcerptsOwedByRow): one of a build before migration 20261205112557, or of a build
-- that marked itself in the column server_processes.excerpts_owed_by_document instead, as the text
-- 20261205112557 first shipped with did. Until 20261205112557_reference_excerpt_owed added
-- reference_excerpt_owed, it cleared excerpt_version alone. The
-- server's reconciliation (docs.Service.RunReferenceExcerptReconciliation) records the excerpt of
-- each mention of a document owed whole, and of each mention whose excerpt_version is null, in a
-- document that is not retired: every row this migration finds, each one rebuild-refs inserts,
-- each new mention that a version which cannot cut inserts (refs.Replacement.Queue), and each one
-- that ClearExcerpts or refs.MarkStaleExcerpts sets null. The route never renders a document to
-- cut one (LEGION-531). The three columns are nullable with no default, a catalog change that
-- rewrites no row. refs_excerpt_drift holds exactly the document mentions whose excerpt_version is
-- null. The reconciliation finds the documents owed whole through a read of reference_excerpt_owed
-- (refs.DriftedExcerptsAt). Once it has caught up, each of its passes reads an empty index and
-- that table's rows rather than every document's mentions. It is a woken loop (duty.RunWoken)
-- with no ticker: it runs a pass at boot, on each wake, and at each due time a pass returns, as
-- when a deferred document falls due.
--
-- The new columns on `refs` are `excerpt_block_id`, `excerpt_text` and `excerpt_version`. The
-- partial index is for `from_kind = 'artifact'` with null `excerpt_version`. On the 2026-10-10
-- production dump the reconciliation's first pass filled 7,498 mentions of 2,150 documents in 248 s
-- at `GOMAXPROCS=2`.
-- replaces: 0092_refs_excerpts.up.sql sha256:c4bd62c1312998401527e35bacb2b2687a1ba7a75f0d71a254a37c9d23974553
-- replaces: 0092_refs_excerpts.up.sql sha256:54a447e3de256fb9f8c54da26a4de2db906f08e8262b6f440073a68b7b321db3
-- replaces: 0092_refs_excerpts.up.sql sha256:c888559ce23287847eeccd024867a9a3cfe49e5af057e8568a0a21dedc5254db
alter table refs
  add column excerpt_block_id text,
  add column excerpt_text text,
  add column excerpt_version integer;
create index refs_excerpt_drift on refs (from_id) where from_kind = 'artifact' and excerpt_version is null;
