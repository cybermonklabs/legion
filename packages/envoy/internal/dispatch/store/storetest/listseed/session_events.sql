
	insert into events (project_key, seq, type, actor, payload, notify, published_at, created_at)
	select 'LT', j + 1, (array['child.added', 'child.status', 'comment.resolved', 'message.accepted', 'artifact.version.created'])[j % 3 + 1],
	       jsonb_build_object('kind', 'session', 'id', ($1::text[])[(j * 3) % cardinality($1::text[]) + 1]),
	       '{"seeded":true}', false,
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second',
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second'
	from generate_series(0, $3::int - 1) j