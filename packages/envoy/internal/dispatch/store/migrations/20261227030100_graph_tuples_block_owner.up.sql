-- pgmigrate:non-transactional
-- A changed block owner must find tuples that name its blocks, including blocks with no stored node.
create index concurrently if not exists graph_tuples_block_owner
    on public.graph_tuples (split_part(to_id, '#', 1) collate "C") where to_kind in ('block', 'comment_block', 'ask_block', 'message_block');
