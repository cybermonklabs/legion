insert into comments (artifact_id, author, body)
values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned')
returning id::text
