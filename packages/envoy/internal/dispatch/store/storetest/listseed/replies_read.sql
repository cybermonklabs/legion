
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $2::text, ($3::text[])[i % cardinality($3::text[]) + 1], md5($1::text || 'answer/' || i)::uuid
	from generate_series(0, $4::int - 1) i
	where i % 7 = 3 and i + cardinality($3::text[]) < $4::int