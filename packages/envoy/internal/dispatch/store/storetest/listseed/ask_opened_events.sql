
	insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at, created_at)
	select a.issue_key, a.artifact_id,
	       row_number() over (partition by a.issue_key, a.artifact_id order by a.created_at, a.id),
	       'ask.opened', a.author,
	       jsonb_build_object(
	           'id', a.id::text, 'issue_key', a.issue_key, 'artifact_id', a.artifact_id::text,
	           'block_id', a.block_id, 'author', a.author, 'kind', a.kind, 'question', a.question,
	           'options', a.options, 'multiple', a.multiple, 'urgency', a.urgency, 'anchor', a.anchor,
	           'state', 'open', 'answer', null,
	           'created_at', to_char(a.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS')
	                         || rtrim(rtrim(to_char(a.created_at at time zone 'UTC', '.US'), '0'), '.') || 'Z',
	           'edited_at', null, 'asked_of', null, 'asked_of_by', null, 'asked_of_at', null,
	           'thread_logins', (select coalesce(array_agg(t.login order by t.login), '{}')
	                             from user_threads t where t.thread_id = a.id)),
	       false, a.created_at, a.created_at
	from asks a
	where a.id = any($1::uuid[])
	order by a.created_at, a.id