insert into comments (issue_key, author, body, reply_to, answers)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'a nested reply', $1::uuid, $2::uuid)
