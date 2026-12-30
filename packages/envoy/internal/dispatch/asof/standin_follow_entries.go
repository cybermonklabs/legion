package asof

// AskFollowEntries stands in for the select of the shared pieces, with the same columns.
func AskFollowEntries(ids string) string {
	return `
		select ev.payload->>'id' as ask_id,
			case when ev.type = 'ask.opened' then ev.payload->'author'->>'id' else ev.actor->>'id' end as session_id,
			ev.id, ev.type, ev.created_at,
			case when ev.type = 'ask.opened' then ev.payload->'author' else ev.actor end as by
		from public.events ev
		where ev.payload->>'id' = any(` + ids + `::text[])
			and (ev.type = 'ask.opened' and ev.payload->'author'->>'kind' = 'session'
				or ev.type = 'ask.handed_back' and ev.actor->>'kind' = 'session')
		union all
		select c.ask_id::text, first.payload->'author'->>'id', first.id, 'comment.created', first.created_at, first.payload->'author'
		from public.comments c
		cross join lateral (
			select e.id, e.payload, e.created_at from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			order by e.id limit 1) first
		where c.ask_id = any(` + ids + `) and first.payload->'author'->>'kind' = 'session'
		union all
		select ev.payload->>'ask_id', ev.payload->>'session_id', ev.id, ev.type, ev.created_at, ev.actor
		from public.events ev
		where ev.type in ('ask.follower_added', 'ask.follower_removed') and ev.payload->>'ask_id' = any(` + ids + `::text[])`
}
