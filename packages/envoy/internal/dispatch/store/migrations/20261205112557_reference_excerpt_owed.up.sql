-- 20261205112557_reference_excerpt_owed.up.sql
-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:781a20e23f3965ae69ba3d2358fc11e452e4735a990ab131f0c70767ec0c2446
-- One row per document whose version a writer could not cut in its request, holding that version.
-- docs.Service.IndexDocumentReferences, which indexes an upload's or a seeded spec's version, owes
-- one for a version of more than 2,000 blocks (docs' deferBlockIndexBlocks), for an upload whose
-- replacement left the document as it was, and for a version whose written tree does not render
-- as its markdown. The document owes every mention row it writes in refs an
-- excerpt of that version, in one row rather than in a null excerpt_version on each mention row
-- (dispatch://INFRA-7808). The document is owed while this row's version is above its freshness
-- (reference_excerpt_freshness, missing reads as 0), so a record that moves the freshness to the
-- version, of this build or of the release before, ends it.
--
-- Its writers: refs.OweExcerpts, which the version write queues in place of setting every mention
-- row null (docs' replaceVersionRefs), raises it to the version and never lowers it; each recorder
-- of this build (refs.QueueRecordExcerpts and refs.RecordExcerpts) deletes it where the version it
-- records is at or above this row's. Its readers, each through its key: refs.StoredExcerpts, which
-- serves no excerpt of an owed document; the retry reads (refs.NextExcerptRetry,
-- refs.NextExcerptRetryAt), which count it as owing; refs.ExcerptsMoved, which answers an owed
-- document's mentions as serving nothing before the record; and refs.MarkStaleExcerpts, which
-- leaves out a document whose row holds its latest version. The drift (refs.DriftedExcerptsAt),
-- which lists an owed document that holds a mention, reads the table whole, since it holds a row
-- only while a document waits for its pass, and the rows the release before's records leave.
--
-- It has no foreign key, as reference_excerpt_freshness (20261204150510) has none:
-- refs.ForgetDocument deletes the row of the document it removes, and rebuild-refs' orphan sweep
-- (refs.sweepOrphans) the row of a document that is gone. It
-- holds a row only while a document waits for its pass, and a row the release before's record
-- leaves behind at or below the freshness it wrote, and has no index but its key. The release
-- before never reads or writes it.
-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:441328fb192353d64044d18eaf2f44de7d5dd05be22b290448e4a59c846667c3
-- replaces: 20261205112557_reference_excerpt_owed.up.sql sha256:b2d5b02587fc426e2043e83a6ee912841ce000070621749ba8b8470712f12af0
--
-- server_process_excerpts_owed_by_document holds one row per server process of this build, keyed
-- by its instance (server_processes.instance). A row means the process reads owed excerpts from
-- reference_excerpt_owed as well as from refs (processes.Process.ExcerptsOwedByDocument).
-- processes.admit writes the row in the same transaction as server_processes. Deregistration and
-- prune delete both rows in one statement. A live server_processes row with no row here belongs to
-- an earlier build that reads owed excerpts from refs alone; while one lives, a version that owes
-- its document also sets each mention row null (refs.ClearExcerpts, processes.ExcerptsOwedByRow).
--
-- The table has no foreign key to server_processes. Adding one takes SHARE ROW EXCLUSIVE on
-- server_processes, which waits on heartbeats. If an earlier build deletes a server_processes row,
-- its row here stays, and readers ignore it because every reader checks live server_processes rows.
--
-- Neither table exists in an earlier release. This migration takes no lock on server_processes,
-- which Dispatch reads on every page, and refuses or rewrites nothing.
--
-- The replaced text registered the same fact in server_processes.excerpts_owed_by_document, whose
-- ALTER TABLE takes ACCESS EXCLUSIVE on server_processes behind every reader and writer. A
-- database that ran that text keeps the unused column, and migration 20261206134926 creates
-- server_process_excerpts_owed_by_document for it.
create table reference_excerpt_owed (
  artifact_id uuid primary key,
  version integer not null
);

create table server_process_excerpts_owed_by_document (
  instance uuid primary key
);
