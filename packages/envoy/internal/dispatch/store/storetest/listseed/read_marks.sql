
	insert into user_agent_read (login, session_id, read_through)
	select $1::text, ($2::text[])[k + 1],
	       $4::timestamptz + (k + ((($3::int - k + n - 1) / n) / 2) * n) * interval '2 minutes' + interval '30 seconds'
	from (select cardinality($2::text[]) as n) sessions, generate_series(0, least(n, $3::int) - 1) k
	where k % 3 = 0