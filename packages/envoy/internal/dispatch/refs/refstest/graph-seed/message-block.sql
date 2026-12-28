insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt,
                            made_at, changed_at, removed_at)
values ($1::uuid, $2, 'message/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
        now(), now(), case when $3::int is null then now() end)
