-- pgmigrate:non-transactional
-- 20261227145824_comments_anchor_cleared.up.sql
--
-- The index behind a settlement's read of the resolved comments that a clear left with no block id
-- (docs' clearedClosedRowsQuery): the comments anchored on the document whose anchor names no block
-- and records the block id a refresh took off it (cleared_block_id), among the marks the document's
-- tree still holds. comments_anchor_artifact (0032) reaches every comment anchored on the document,
-- so through it that read would visit each of them at every settlement.
--
-- The key is the cast of the anchor's document id that comments_anchor_artifact keys, which the
-- read compares with the document's id; that index already casts the id of every row, so this one
-- refuses no row it does not. The predicate is the read's own two clauses, as in
-- 20261227145205_asks_anchor_cleared, which builds the same index on asks and says why the mark id
-- is no key column. This is a migration of its own because a marked migration holds one concurrent
-- build.
--
-- Cost: one entry for each comment whose anchor names no block and records a clear. Other indexes of
-- comments already name anchor, so no update that was HOT stops being one.
--
-- It is built concurrently, outside the runner's transaction: every comment write writes comments,
-- and a concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on. It
-- is a performance index: no constraint and no later migration depends on it. A failed build leaves
-- an INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds
-- again on its next attempt or boot.
create index concurrently if not exists comments_anchor_cleared
    on comments (((anchor->>'artifact_id')::uuid))
    where anchor->>'block_id' is null and anchor ? 'cleared_block_id';
