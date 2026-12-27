
	insert into messages (id, author, body, target, in_reply_to, created_at)
	select md5($1::text || 'own-reply/' || i)::uuid, jsonb_build_object('kind', 'user', 'id', $2::text), 'And ' || i,
	       'session:' || ($3::text[])[i % cardinality($3::text[]) + 1], md5($1::text || 'root/' || i)::uuid,
	       $5::timestamptz + i * interval '2 minutes' + interval '90 seconds'
	from generate_series(0, $4::int - 1) i where i % 3 = 0