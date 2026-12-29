-- pgmigrate:non-transactional
-- A changed block owner must find tuples that name its blocks, including blocks with no stored node.
-- The test for null leaves out no row, since to_id holds none. It keeps a read that names no block's owner off this index:
-- the list of kinds alone would let such a read in, and the planner reads the whole index where the statistics show a small table.
create index concurrently if not exists graph_tuples_block_owner_key
    on public.graph_tuples (split_part(to_id, '#', 1) collate "C")
    where to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and (split_part(to_id, '#', 1) collate "C") is not null;
