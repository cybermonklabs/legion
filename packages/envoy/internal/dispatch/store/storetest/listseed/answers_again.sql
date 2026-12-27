
	insert into messages (id, author, body, target, in_reply_to, created_at)
	select md5($1::text || 'answer-again/' || i)::uuid, jsonb_build_object('kind', 'session', 'id', ($2::text[])[i % cardinality($2::text[]) + 1]),
	       'More on ' || i, 'session:' || ($2::text[])[i % cardinality($2::text[]) + 1], md5($1::text || 'answer/' || i)::uuid,
	       $4::timestamptz + i * interval '2 minutes' + interval '2 minutes'
	from generate_series(0, $3::int - 1) i where i % 2 = 0