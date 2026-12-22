-- 20261108070100_document_block_versions_windows_owed_backfill.up.sql — the document window
-- marker's one backfill, as 20261107203841 is the items'.
--
-- 20261108070000 adds windows_owed_at to document_block_versions and has the version write and
-- 0122's trigger set it from then on. That marks nothing already stored: a document whose
-- windows stopped standing for the blocks the index holds before the column existed is marked
-- by nothing until its next version or a re-index (below), so until then the window arm would
-- pass over it. This marks every such document once for refs.DocumentsOwedWindows
-- (refs/blocks.go), which reads windows_owed_at: the document's windows no longer stand - no stamp
-- at the version its blocks are indexed at
-- (embedding_window_states, 20261104010400), or no window row at all -
-- and the arm would take it, which is a document the block index has reached (its row carries
-- the version its blocks are indexed at) or one holding a block.
--
-- `d.version is not null or held.artifact_id is not null`, and not the block alone; the arm's
-- query spells the test `v.version is not null or held.block is not null`, and takes a retired
-- document as well (refs' documentsOwedWindowsQuery). A version holding no block is the arm's
-- too - an issue created with no spec carries a spec.md whose markdown is empty, so the index
-- holds no document_blocks row for it - and the arm windows such a document to no window, which
-- deletes whatever windows a version that did hold blocks left behind and clears the marker in
-- the one statement (refs.WriteDocumentWindows). A backfill that required a block would mark no
-- such document: measured as UPDATE 0 for a document in that state (INFRA-988). Nothing marks one
-- later but a new version of it or a block-index pass that re-indexes it
-- (refs.RevisionFenceStatement), and a run of rebuild-refs owes every document such a pass.
-- Until one of those, its stale windows would outlive this upgrade.
--
-- A migration of its own, because each of the pair is one transaction and this one's work grows
-- faster with the deployment than the column migration's. Both read every row of the table, but
-- that migration's index build writes no entry, where this one also reads the window stamps, the
-- window rows and the blocks, and writes each row it marks. Run beside the column it would hold
-- document_block_versions' ACCESS EXCLUSIVE - taken by that migration's ALTER and held to its
-- commit - for its whole read and update. Every version write that carries markdown upserts
-- into that table through 0122's trigger, so no such version could be written until that
-- commit. Alone, an UPDATE takes ROW EXCLUSIVE: a writer of another document's row does not
-- wait at all, and one whose row this statement has already marked waits for the commit.
--
-- It is written as left joins - the anti-joins on the window stamp and the window rows, and a
-- left join to the documents holding a block - rather than as correlated `exists` and `not
-- exists` probes under an `or`, as the items' backfill is and for the same reason: that is the
-- cheaper of the two readings of one predicate (INFRA-988). The table is small - 9,881 rows on
-- the load-test deployment, fewer in production - so this is one pass of it with three hash
-- joins.
--
-- The marker is empty for the already-stale documents between 20261108070000 and this
-- migration. Nothing reads it there that did not already behave that way: those documents have
-- had no window written since they went stale, so an arm that does not list them leaves them
-- exactly as the release before this one did, and this migration ends it.
--
-- It rewrites no value any reader had before it, and `windows_owed_at is null` is what holds it
-- to that: a document already marked - by a write since the column arrived, or by a run of this
-- statement - keeps the moment it carries, so running this twice marks no row a second time.
-- The arm reads a marker only as set or not set (`windows_owed_at is not null`), so a second
-- write of a marked row would change nothing the arm reads; the guard spares those rows the
-- write. The rows it does mark carry null and are new work owed rather than a rewrite. Its own
-- lock waits are bounded as every transactional migration's are (pgmigrate.LockTimeout): a
-- writer holding a row it wants for longer than that fails that attempt, and the runner tries
-- again while the run's retry budget lasts (pgmigrate.RetryLockTimeouts).
-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:9062e77a827597bfd645104bd9d3794823936c75360786cf31adc6344d7b280d
-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:3b1f906e361542bd1db0b1e69d3d5e71c8d9d2db4430301a9ef4c9b02300b991
-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:f8b6f30abb95c0150117558b4be77e157894f4b3b56c5c13dcc1675ef919077b
--
-- This file was edited after it had been applied, before it first merged. A runner never applies
-- a version it has recorded again (store.Migrate), so an edit reaches only databases that have
-- not applied it. That was safe then and only then: the migration had not yet been in a release -
-- the pull request that added it corrected it - so the only databases that had run the earlier
-- text were a load-test deployment, since deleted, and test databases, which are built again from
-- the whole set. A migration that had shipped would have needed a later one that re-runs it
-- instead, as 0044 does for 0043. This one has shipped since, and pgmigrate.CheckEdits refuses an
-- edit of it that changes a statement.
update document_block_versions v set windows_owed_at = now() from (
  select d.artifact_id from document_block_versions d
  left join embedding_window_states w
         on w.kind = 'document_block'
        and w.owner_key = d.artifact_id::text
        and w.block_state = coalesce(d.version::text, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'document_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = d.artifact_id::text
  left join (
    select b.artifact_id from document_blocks b group by 1
  ) held on held.artifact_id = d.artifact_id
  where d.windows_owed_at is null
    and (d.version is not null or held.artifact_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where v.artifact_id = owed.artifact_id;
