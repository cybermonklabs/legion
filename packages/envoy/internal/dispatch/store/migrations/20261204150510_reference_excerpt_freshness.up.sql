-- 20261204150510_reference_excerpt_freshness.up.sql
-- replaces: 20261204150510_reference_excerpt_freshness.up.sql sha256:e82289f0977a7fc5d14b17e23d0ed152d00ef8a025c5c6c75503eae2892ae10b
--
-- One row per document: the version at which a writer of this build last checked every mention
-- row the document writes in refs, so that a version whose cut leaves a mention's excerpt as it
-- was writes no row of refs. Each mention row keeps its own excerpt_version as the release before
-- this one reads it (null: owed; set: the cut of the document's latest version, or of the text a
-- reconciliation read at that version); this row says once for the document what that build stamps
-- on every row.
--
-- Its writers: every recorder of this build (refs.QueueRecordExcerpts, which a version write, the
-- block-index pass, the forms drain and the seed queue, and refs.RecordExcerpts, the excerpt
-- reconciliation's) sets it to the version it records where it is missing or below that version.
-- refs.MarkStaleExcerpts sets it to the document's latest version where four things hold: that
-- version is above both this row and the document's owed row (reference_excerpt_owed); the
-- document is not retired; it is not owed whole (its owed row is not above this row); and no row
-- of the document is owed or stamped below that version. Otherwise it leaves this row behind for
-- the recorder of that version. Its readers: each recorder, which writes a row stamped below its
-- version whose cut changed only where this row is missing or below that version
-- (refs.ExcerptsMoved reads it for the same rule in a version write's read phase);
-- refs.MarkStaleExcerpts, which owes a document's rows only where this row and the document's
-- owed row are both missing or behind its latest version; the reads that compare it with the owed
-- row to find whether a document is owed whole (refs.StoredExcerpts, refs.ExcerptsMoved,
-- refs.DriftedExcerptsAt, and the retry reads refs.NextExcerptRetry and refs.NextExcerptRetryAt);
-- and the seed's settled-database counts and checksums (cmd/dispatch-seed).
--
-- It has no foreign key, as reference_excerpt_backoff (0152) has none: refs.ForgetDocument deletes
-- the row of the document it removes, and rebuild-refs' orphan sweep (refs.sweepOrphans) the row of
-- a document that is gone. The table holds one row per document that a recorder of this build or
-- refs.MarkStaleExcerpts has checked, and has no index but its key. The previous release never
-- reads or writes it.
-- replaces: 20261204150510_reference_excerpt_freshness.up.sql sha256:e4df472105bef89dc76e522028ed9c1431eb7440e2667ddf61668d9b11e974c2
-- replaces: 20261204150510_reference_excerpt_freshness.up.sql sha256:944be7fd590d16d63fb86bd0ca02eb8bf674cd884058f6c43e0c08ccdf77e944
create table reference_excerpt_freshness (
  artifact_id uuid primary key,
  version integer not null
);
