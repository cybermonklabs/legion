-- pgmigrate:non-transactional
-- 20261206171414_graph_tuples_from_block_owner_index.up.sql - the graph tuples from an item's block, by the item that owns it (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copied project of a graph tuple's end of kind ask_block, comment_block or message_block is
-- the project of the item node that owns the block, which dispatch_node_visible reads by the
-- owner address split_part(split_part(<end id>, '#', 1), '/', 1) and '/', 2) (plan section 1,
-- group GT). graphstore's repair after a write that fills a node's project (plan section 5 rule 4)
-- finds the tuples whose from end is a block of that item by those two parts, as the base reads an
-- item block's owner. The index is partial on the three block kinds, so a value and every other end
-- stay out of it. Only the owner-run repair reads it: its expressions call split_part, which is not
-- leakproof, so no request read keeps it (api's indexDisposition names it system-only), and
-- graphstore's index inventory lists it among the later, concurrent builds of graph_tuples.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists graph_tuples_from_block_owner
    on graph_tuples (split_part(split_part(from_id, '#', 1), '/', 1), split_part(split_part(from_id, '#', 1), '/', 2)) where from_kind in ('ask_block', 'comment_block', 'message_block');
