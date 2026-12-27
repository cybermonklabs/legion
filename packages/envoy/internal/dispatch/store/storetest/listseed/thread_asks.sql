
	insert into asks (id, issue_key, artifact_id, author, question, created_at)
	values ($1::uuid, 'LS-1', null, jsonb_build_object('kind', 'session', 'id', $3::text), 'Which way for the issue?', $4::timestamptz),
	       ($2::uuid, null, $5::uuid, jsonb_build_object('kind', 'session', 'id', $3::text),
	        'Which way for the document?', $4::timestamptz)