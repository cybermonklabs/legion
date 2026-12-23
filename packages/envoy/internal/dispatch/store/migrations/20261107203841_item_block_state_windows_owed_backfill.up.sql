-- 20261107203841_item_block_state_windows_owed_backfill.up.sql — the window marker's one
-- backfill.
--
-- 20261107194001 adds windows_owed_at to the three item state tables and has the trigger set it
-- on every write of an item's text from then on. That marks nothing already stored: an item
-- whose windows stopped standing for its blocks before the column existed is marked by nothing
-- until a later write of its text, a re-index of it or a run of rebuild-refs (below). The window
-- arm does not read the block index's own owed_at, so until then it would pass over the item.
-- This marks every such item once for refs.ItemsOwedWindows
-- (refs/item_blocks.go), which reads windows_owed_at: the item's windows no longer stand - no
-- stamp at the state its blocks are in now (embedding_window_states, 20261104010400), or no
-- window row at all - and the arm would take it, which is an item the block index has reached
-- (its state row carries the sum of the text it was indexed from) or an item holding a current
-- block.
--
-- `d.body_sha256 is not null or held.comment_id is not null` (held.message_id and held.ask_id in
-- the other two updates), and not the block alone; the arm's query spells the same test
-- `s.body_sha256 is not null or held.block is not null` (refs' itemsOwedWindowsQuery). An item
-- indexed to no current block is the arm's too, and the arm windows it to no window, which
-- deletes the windows its old text left and clears the marker in the one statement
-- (refs.WriteItemWindows). A backfill that required a block would mark no such item: measured as
-- UPDATE 0 for a comment holding 0 blocks and 1 stale window (INFRA-988). Nothing marks such an
-- item later but a write of its text, a re-index of it (refs.ItemIndexing.queueRecordIndexed) or
-- a run of rebuild-refs (refs.RebuildAll), so until one of those its stale windows would outlive
-- this upgrade.
--
-- A migration of its own, because each of the pair is one transaction and this one's work grows
-- faster with the deployment than the column migration's. Both read every state row, but that
-- migration's index builds write no entry, where this one also reads the window stamps, the window
-- rows and the blocks, and writes each row it marks. Run beside the column it would have held
-- the three tables' ACCESS EXCLUSIVE - taken by that migration's first ALTER and held to its
-- commit - for its whole read and update: measured at 8.5 s on 511,595 comment state rows with
-- every row marked, which is 8.5 s in which no comment, message or ask can be added or have its
-- text edited, since the trigger on those writes upserts into those tables. Alone, an UPDATE
-- takes ROW EXCLUSIVE: a writer of another item's row does not wait at all, and one whose row
-- this statement has already marked waits for the commit. The same seconds then cost
-- concurrency rather than availability.
--
-- Each statement is written as left joins - the anti-joins on the window stamp and the window
-- rows, and a left join to the items holding a positioned block - rather than as the correlated
-- `exists` and `not exists` probes under an `or`, because that is the cheaper of the two
-- readings of one predicate: 2.92 s against 13.7 s a pass at that size (INFRA-988). The arm
-- itself reads a lateral join instead, because an arm reads the few marked rows where this reads
-- the whole table once.
--
-- The marker is empty for the already-stale items between 20261107194001 and this migration.
-- Nothing reads it there that did not already behave that way: those items have had no window
-- written since they went stale, so an arm that does not list them leaves them exactly as the
-- release before this one did, and this migration ends it. A new build that reaches this
-- database with only the first migration applied therefore under-lists and writes nothing
-- wrong, and a database holding both before that build serves is already settled.
--
-- It rewrites no value any reader had before it, and `windows_owed_at is null` is what holds it
-- to that: an item already marked - by a write since the column arrived, or by a run of this
-- statement - keeps the moment it carries, so running this twice marks no row a second time.
-- Without that guard the same statement answered UPDATE 7 over the rows it had just marked
-- itself (INFRA-988), and so wrote each of those rows again. The arm reads a marker only as set
-- or not set (`windows_owed_at is not null`), so that second write changed nothing the arm
-- reads; the guard spares those rows the write. The rows it does mark carry null and are new
-- work owed rather than a rewrite. Its own lock waits are bounded as every transactional
-- migration's are (pgmigrate.LockTimeout): a writer holding a state row it wants for longer than
-- that fails that attempt, and the runner tries again while the run's retry budget lasts
-- (pgmigrate.RetryLockTimeouts).
-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:54ad9f94d96bc0788f44b6ea446c52778324510a2cf3123982f84de9dc79fe65
-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:ac2db83844209bd7604ef8693a60cb1c0466110ad3e4645918e8d942942b4ea0
-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:115a240dad4bb22037d6244939f51e044bd11ea1170d674bc5160bdebb7ba29a
--
-- This file was edited after it had been applied, before it first merged. A runner never applies
-- a version it has recorded again (store.Migrate), so an edit reaches only databases that have
-- not applied it. That was safe then and only then: the migration had not yet been in a release -
-- the pull request that added it corrected it - so the only databases that had run the earlier
-- text were a load-test deployment, since deleted, and test databases, which are built again from
-- the whole set. A migration that had shipped would have needed a later one that re-runs it
-- instead, as 0044 does for 0043. This one has shipped since, and pgmigrate.CheckEdits refuses an
-- edit of it that changes a statement.
update comment_block_state s set windows_owed_at = now() from (
  select d.comment_id from comment_block_state d
  left join embedding_window_states w
         on w.kind = 'comment_block'
        and w.owner_key = 'comment/' || d.comment_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'comment_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'comment/' || d.comment_id::text
  left join (
    select b.comment_id from comment_blocks b where b.position is not null group by 1
  ) held on held.comment_id = d.comment_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.comment_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.comment_id = owed.comment_id;

update message_block_state s set windows_owed_at = now() from (
  select d.message_id from message_block_state d
  left join embedding_window_states w
         on w.kind = 'message_block'
        and w.owner_key = 'message/' || d.message_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'message_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'message/' || d.message_id::text
  left join (
    select b.message_id from message_blocks b where b.position is not null group by 1
  ) held on held.message_id = d.message_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.message_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.message_id = owed.message_id;

update ask_block_state s set windows_owed_at = now() from (
  select d.ask_id from ask_block_state d
  left join embedding_window_states w
         on w.kind = 'ask_part'
        and w.owner_key = 'ask/' || d.ask_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'ask_part'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'ask/' || d.ask_id::text
  left join (
    select b.ask_id from ask_blocks b where b.position is not null group by 1
  ) held on held.ask_id = d.ask_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.ask_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.ask_id = owed.ask_id;
