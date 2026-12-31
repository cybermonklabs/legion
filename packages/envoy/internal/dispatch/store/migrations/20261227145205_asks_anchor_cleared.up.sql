-- pgmigrate:non-transactional
-- 20261227145205_asks_anchor_cleared.up.sql
--
-- The index behind a settlement's read of the closed asks that a clear left with no block id
-- (docs' clearedClosedRowsQuery): the asks anchored on the document whose anchor names no block and
-- records the block id a refresh took off it (cleared_block_id), among the marks the document's tree
-- still holds. asks_anchor_artifact_id (0148) reaches every ask anchored on the document, so through
-- it that read would visit each of them at every settlement.
--
-- The key is the guarded cast of the anchor's document id that asks_anchor_artifact_id keys, which
-- the read compares with the document's id. The predicate is the read's own two clauses, which the
-- planner proves under the generic plan, so the index holds only the rows the read can return. The
-- mark id is not a key column: a browser's edit can make a mark id any length, and a B-tree entry
-- holds at most 2704 bytes, so a long one would fail the write of its row. A change to the read's
-- key or clauses owes a migration that builds the index again with it
-- (TestTheReadOfUnplacedClosedAnchorsSearchesTheirClearedAnchorIndexes).
--
-- Cost: one entry for each ask whose anchor names no block and records a clear. Other indexes of
-- asks already name anchor, so no update that was HOT stops being one.
--
-- It is built concurrently, outside the runner's transaction: every ask write writes asks, and a
-- concurrent build takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on. It is a
-- performance index: no constraint and no later migration depends on it. A failed build leaves an
-- INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on its next attempt or boot.
create index concurrently if not exists asks_anchor_cleared
    on asks ((case when anchor->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (anchor->>'artifact_id')::uuid end))
    where anchor->>'block_id' is null and anchor ? 'cleared_block_id';
