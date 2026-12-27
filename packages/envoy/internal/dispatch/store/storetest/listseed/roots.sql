
	insert into messages (id, author, body, target, created_at)
	select md5($1::text || 'root/' || i)::uuid, jsonb_build_object('kind', 'user', 'id', $2::text), 'Question ' || i,
	       'session:' || ($3::text[])[i % cardinality($3::text[]) + 1], $5::timestamptz + i * interval '2 minutes'
	from generate_series(0, $4::int - 1) i