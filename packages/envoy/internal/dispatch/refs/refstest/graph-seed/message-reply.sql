insert into messages (issue_key, author, body, in_reply_to)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'reply', $1::uuid)
