
	insert into user_ask_snooze (login, ask_id, snoozed_until)
	select $1::text, md5('listseed/ask/' || k)::uuid, $3::timestamptz + interval '40 days' + k * interval '1 minute'
	from generate_series(0, $2::int - 1) k