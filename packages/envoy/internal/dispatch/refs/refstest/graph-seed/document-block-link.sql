insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
values ($1::uuid, $2, $3, $4, $5, 'mentions', 1, 'block', $3)
