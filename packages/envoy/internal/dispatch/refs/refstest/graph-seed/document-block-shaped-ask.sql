insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
values ($1::uuid, 'b1', $2, 'block', $3, 'shaped', 1, 'ask', $4)
