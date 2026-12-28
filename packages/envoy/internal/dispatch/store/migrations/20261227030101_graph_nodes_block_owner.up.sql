-- pgmigrate:non-transactional
-- A changed block owner must find its block nodes, including nodes of blocks that are gone.
create index concurrently if not exists graph_nodes_block_owner
    on public.graph_nodes (split_part(id, '#', 1) collate "C") where kind in ('block', 'comment_block', 'ask_block', 'message_block');
