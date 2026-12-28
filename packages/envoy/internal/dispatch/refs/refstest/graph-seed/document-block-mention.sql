insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
values ($1::uuid, 'b1', $2, 'block', $3, 'mentions', 1)
