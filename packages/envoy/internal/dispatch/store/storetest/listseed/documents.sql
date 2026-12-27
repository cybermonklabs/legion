
	insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
	values ($1::uuid, 'LS-1', 'LS', 'anchors', 'anchors.md', 'doc', '{"kind":"user","id":"lists-author"}'::jsonb, $4::timestamptz),
	       ($2::uuid, null, 'LS', 'big-document', 'big-document.md', 'doc', '{"kind":"user","id":"lists-author"}'::jsonb, $4::timestamptz),
	       ($3::uuid, null, 'LT', 'asks', 'asks.md', 'doc', '{"kind":"user","id":"lists-author"}'::jsonb, $4::timestamptz)
	union all
	select md5('listseed/mark-document/' || n)::uuid, null, 'LT', 'mark-' || n, 'mark-' || n || '.md', 'doc',
	       '{"kind":"user","id":"lists-author"}'::jsonb, $4::timestamptz + n * interval '1 second'
	from generate_series(1, $5::int) n