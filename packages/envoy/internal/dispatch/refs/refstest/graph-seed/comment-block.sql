insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
                            made_at, changed_revision, changed_at, removed_at)
values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
        now(), 1, now(), case when $3::int is null then now() end)
