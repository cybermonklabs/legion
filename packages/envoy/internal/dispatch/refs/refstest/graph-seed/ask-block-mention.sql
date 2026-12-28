insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
values ($1::uuid, $2, 'ask/' || $1 || '#' || $2, 'issue', 'CORE-1', 'mentions')
