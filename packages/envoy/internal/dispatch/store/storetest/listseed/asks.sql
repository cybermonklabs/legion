
	insert into asks (id, issue_key, artifact_id, author, question, state, answer, resolution, created_at)
	select md5('listseed/ask/' || k)::uuid,
	       case k % 5 when 0 then 'LS-2' when 1 then 'LT-1'
	                  when 2 then 'LS-3' when 3 then 'LT-2' end,
	       case when k % 5 = 4 then (($4::text[])[(k / 5) % 2 + 1])::uuid end,
	       case when k % 10 = 9 then '{"kind":"user","id":"person-3"}'::jsonb
	            else jsonb_build_object('kind', 'session', 'id', ($1::text[])[((k / 2) * 11 + 1) % cardinality($1::text[]) + 1]) end,
	       'Question ' || k,
	       case (k / 5) % 4 when 0 then 'open' when 1 then 'answered' else 'resolved' end,
	       case when (k / 5) % 4 = 1 then jsonb_build_object('user', 'person-4', 'selected', '[]'::jsonb,
	            'text', 'Yes.', 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour') end,
	       case (k / 5) % 4
	            when 2 then jsonb_build_object('kind', 'resolved', 'reason', 'Settled.',
	                 'actor', '{"kind":"user","id":"person-4"}'::jsonb, 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour')
	            when 3 then jsonb_build_object('kind', 'withdrawn', 'reason', '',
	                 'actor', '{"kind":"user","id":"lists-author"}'::jsonb, 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour') end,
	       $3::timestamptz + k * interval '1 minute'
	from generate_series(0, $2::int - 1) k