
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select 'LS-1', earlier.top + s, (array['child.added', 'child.status', 'comment.resolved', 'message.accepted', 'artifact.version.created'])[(s - 1) % 5 + 1],
	       case when (s - 1) % 5 < 3 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[s % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"lists-author"}'::jsonb end,
	       '{"seeded":true}', false, $2::timestamptz + s * interval '1 second', $2::timestamptz + s * interval '1 second'
	from (select coalesce(max(seq), 0) as top from events where issue_key = 'LS-1') earlier,
	     generate_series(1, $3::int) s