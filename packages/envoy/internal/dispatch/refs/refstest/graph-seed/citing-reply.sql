insert into comments (issue_key, author, body, reply_to)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'a reply that cites', $1::uuid)
returning id::text
