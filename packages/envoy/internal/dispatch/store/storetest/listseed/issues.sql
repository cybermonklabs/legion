
	insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, closed_at, rank)
	select project || '-' || number, project, number, title, status,
	       '{"kind":"user","id":"lists-author"}'::jsonb, $1::timestamptz, $1::timestamptz,
	       case when status = 'done' then $1::timestamptz + interval '1 day' end,
	       'r' || lpad(number::text, 6, '0')
	from (values ('LS', 1, 'The issue with many comments', 'todo'),
	             ('LS', 2, 'An open issue with asks', 'todo'),
	             ('LS', 3, 'A closed issue with asks', 'done'),
	             ('LT', 1, 'Another open issue with asks', 'todo'),
	             ('LT', 2, 'Another closed issue with asks', 'done')) fixed (project, number, title, status)
	union all
	select 'LT-' || (n + 2), 'LT', n + 2, 'Marked issue ' || n, 'triage',
	       '{"kind":"user","id":"lists-author"}'::jsonb, $1::timestamptz + n * interval '1 second', $1::timestamptz + n * interval '1 second',
	       null, 'r' || lpad((n + 2)::text, 6, '0')
	from generate_series(1, $2::int) n