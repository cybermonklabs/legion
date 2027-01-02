-- pgmigrate:non-transactional
-- A changed block owner must find its block nodes, including nodes of blocks that are gone.
-- The test for null leaves out no row, since id holds none. It keeps a read that names no block's owner off this index:
-- the list of kinds alone would let such a read in, and the planner reads the whole index where the statistics show a small table.
create index concurrently if not exists graph_nodes_block_owner_key
    on public.graph_nodes (split_part(id, '#', 1) collate "C")
    where kind in ('block', 'comment_block', 'ask_block', 'message_block') and (split_part(id, '#', 1) collate "C") is not null;
