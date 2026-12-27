
	update events set payload = jsonb_set(payload, '{opened_event_id}', to_jsonb(id))
	where type = 'ask.opened' and payload->>'id' = any($1::text[]) and not payload ? 'opened_event_id'