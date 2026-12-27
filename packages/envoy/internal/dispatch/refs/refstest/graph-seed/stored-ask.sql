insert into asks (artifact_id, author, question, anchor)
values ($1::uuid, '{"kind":"user","id":"alice"}', 'held by the store?', jsonb_build_object('artifact_id', $1::text))
returning id::text
