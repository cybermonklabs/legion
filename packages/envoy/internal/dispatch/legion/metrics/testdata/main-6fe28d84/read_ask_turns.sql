
		select issue_key, created_at, type, coalesce(payload->>'id', ''), coalesce(actor->>'id', ''),
			coalesce(actor->>'kind', '')
		from events
		where issue_key = any($1) and type = any($2)
		order by created_at, id
	