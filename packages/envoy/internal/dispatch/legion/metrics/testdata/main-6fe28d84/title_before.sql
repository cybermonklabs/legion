
	select session.id, (
		select event.actor -> 'origin' ->> 'session_title'
		from events event
		where event.actor ->> 'kind' = 'session' and event.actor ->> 'id' = session.id
		  and event.id <= $2 and coalesce(event.actor -> 'origin' ->> 'session_title', '') <> ''
		order by event.created_at desc, event.id
		limit 1)
	from unnest($1::text[]) as session(id)