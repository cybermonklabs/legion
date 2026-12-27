insert into asks (artifact_id, author, question)
values ($1::uuid, '{"kind":"user","id":"alice"}', 'owned?')
