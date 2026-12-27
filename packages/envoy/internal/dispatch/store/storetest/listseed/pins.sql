
	insert into user_agent_pin (login, session_id, pinned_at)
	select $1::text, ($2::text[])[k + 1], $3::timestamptz + k * interval '1 minute'
	from generate_series(0, cardinality($2::text[]) - 1) k
	where k % 4 = 0