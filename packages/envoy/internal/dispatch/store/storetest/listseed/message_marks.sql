
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
	select $2::text, md5($1::text || 'root/' || i)::uuid, $4::timestamptz + i * interval '2 minutes' + interval '10 minutes'
	from generate_series(0, $3::int - 1) i