update document_blocks set node_kind = 'block', node_address = node_id
where artifact_id = $1::uuid and block_id = 'b2'
