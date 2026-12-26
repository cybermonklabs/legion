insert into comments (issue_key, author, body, ask_id, replies_to_block)
values ('CORE-1', '{"kind":"user","id":"alice"}', 'about that part', $1::uuid, $2)
