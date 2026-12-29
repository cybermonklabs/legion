insert into comments (issue_key, author, body, ask_id)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'an answer', $1::uuid)
