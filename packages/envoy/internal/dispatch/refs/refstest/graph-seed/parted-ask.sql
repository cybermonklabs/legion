insert into asks (issue_key, author, question)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'a question in parts?')
returning id::text
