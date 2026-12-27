insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, 'issue', $3, 'mentions')
