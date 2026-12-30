insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
values ($1::uuid, $2, 'message/' || $1 || '#' || $2, 'artifact', $3, 'mentions')
