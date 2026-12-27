insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'stored')
returning id::text
