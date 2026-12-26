insert into asks (issue_key, author, question, anchor)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'anchored?', jsonb_build_object('artifact_id', $1::text))
returning id::text
