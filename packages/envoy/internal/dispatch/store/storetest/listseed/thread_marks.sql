
	insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, dismissed_at)
	select $1::text, md5('listseed/issue-comment/' || n)::uuid, 'comment', 'LS', 'LS-1',
	       $4::timestamptz + n * interval '1 second' + interval '1 minute',
	       case when n % 9 = 0 then $4::timestamptz + n * interval '1 second' + interval '1 hour' end
	from (select n from generate_series(1, $2::int) n where n % 10 <> 5 and n % 25 <> 0 order by n limit $3::int) roots