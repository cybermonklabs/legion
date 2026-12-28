insert into messages (issue_key, author, body)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'root')
returning id::text
