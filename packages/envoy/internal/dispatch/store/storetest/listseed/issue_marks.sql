
	insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
	select $1::text, 'LT-' || (n + 2), n % 10 = 0, n % 5,
	       case when n % 7 = 0 then '["b-1"]' else '[]' end::jsonb, n
	from generate_series(1, $2::int) n