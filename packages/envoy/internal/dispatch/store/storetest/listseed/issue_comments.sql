
	with seeded_comments as (
	insert into comments (id, issue_key, author, body, anchor, reply_to, ask_id, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, deleted_at, deleted_by)
	select md5('listseed/issue-comment/' || n)::uuid, 'LS-1',
	       case when n % 3 = 0 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[n % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"lists-author"}'::jsonb end,
	       'Comment ' || n || ' on the issue.',
	       case when n % 25 <> 0 and n % 4 <> 0 and n % 10 <> 5 then jsonb_build_object('artifact_id', $2::text, 'quote', 'line ' || n) end,
	       case when n in (5005, 5015) then md5('listseed/issue-comment/1')::uuid
	            when n % 10 = 5 then md5('listseed/issue-comment/' || (n - 1))::uuid end,
	       case when n % 25 = 0 then $3::uuid end,
	       case when n = 5015 then 'comment/' || md5('listseed/issue-comment/1')::uuid::text || '#b1' end,
	       case when n = 5015 then 'Comment 1 on the issue.' end,
	       case when n = 5015 then 0 end,
	       $4::timestamptz + (n - case when n % 50 = 2 then 1 else 0 end) * interval '1 second',
	       case when n % 20 = 7 then $4::timestamptz + n * interval '1 second' + interval '1 hour' end,
	       case when n % 20 = 7 then '{"kind":"user","id":"lists-author"}'::jsonb end
	from generate_series(1, $5::int) n
	returning id, body
	)
	insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
	select c.id, 'b1', 'comment/' || c.id::text || '#b1', 0, 'paragraph', encode(sha256(convert_to(c.body, 'UTF8')), 'hex'),
	       c.body, $4::timestamptz, $4::timestamptz, 1, $4::timestamptz
	from seeded_comments c where c.id = $6::uuid