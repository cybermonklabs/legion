insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'excerpt', 1, now())
