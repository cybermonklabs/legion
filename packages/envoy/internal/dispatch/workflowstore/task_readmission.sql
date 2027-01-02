with edits as materialized (
	select id, seq, type,
		payload->>'status' as status, nullif(payload->>'parent', '') as parent,
		payload->>'parent' is null or payload->>'parent' = '' or not $4::boolean and seq > $5::bigint as root,
		type = 'issue.updated' as moved,
		coalesce(payload->'changed' @> '"closed_at"'::jsonb, false) as cleared,
		coalesce(actor->>'kind' = 'user' and actor->>'id' <> '', false) as person,
		coalesce(actor->>'kind' = 'session' and actor->>'id' = $2, false) as daemon,
		coalesce(payload->>'status_role' = 'controller', false) as controller,
		coalesce(payload->'labels', '[]'::jsonb) as labels,
		payload #>> '{close,disposition}' as disposition,
		coalesce(payload #> '{close,production_results_pending}' = 'true'::jsonb, false) as production_pending,
		coalesce(actor->'proven' = 'true'::jsonb and not (actor ? 'act'), false) as direct,
		payload #>> '{close,request_id}' as request_id, payload->>'closed_at' as closed_at
	from events where issue_key = $1 and (type in ('issue.created', 'issue.closed', 'issue.reopened')
		or type = 'issue.updated' and payload->'changed' @> '"status"'::jsonb)
), closes as materialized (
	select id, seq, parent, root, disposition = 'ordinary' as personal_done
	from edits where type = 'issue.closed' and status = 'done' and closed_at <> ''
		and ((disposition = 'verified'
			and request_id ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
			and (root or daemon or person))
			or (disposition = 'ordinary' and request_id is null and person and direct and production_pending))
), closed as (
	select c.* from closes c
	where not c.personal_done or not exists (select from edits e where e.type = 'issue.closed' and e.seq > c.seq)
	order by c.seq desc limit 1
), clear as (
	select e.*, c.root as closed_as_root from edits e, closed c where e.seq > c.seq and e.moved order by e.seq limit 1
), clear_authorized as (
	select id, seq from clear where cleared and (person or controller)
		and (status = 'todo' or closed_as_root and status in ('backlog', 'icebox', 'triage'))
), todo as (
	select e.id, e.seq from edits e, closed c, clear_authorized a
	where e.seq >= a.seq and e.seq > $3::bigint and e.moved and e.status = 'todo'
		and e.parent is not distinct from c.parent
		and (e.person or e.controller and not e.daemon and (not c.root or e.seq = a.seq))
		and (not c.root or exists (
			select from jsonb_array_elements_text(case when jsonb_typeof(e.labels) = 'array'
				then e.labels else '[]'::jsonb end) label where lower(label) = 'legion'))
	order by e.seq desc limit 1
), effects as materialized (
	select e.id, e.seq, e.type, e.payload
	from closed c, todo t, lateral (
		select id, seq, type, payload from events
		where issue_key = $1 and seq > c.seq and (
			type in ('result.recorded', 'result.retracted')
				and (c.root or payload->>'check_issue' = $1 and payload->>'issue' = $1)
				and (not c.personal_done or type = 'result.retracted' or payload->'after_personal_done' = to_jsonb(c.seq))
			or type = 'issue.stopped' and not c.root and seq > t.seq)
		order by seq
		offset 0
	) e
), retractions as (
	select id, seq, payload from effects where type = 'result.retracted'
), failures as (
	select e.id, e.seq, exists (select from retractions r
		where r.seq > e.seq and r.payload->>'result_id' = e.payload->>'result_id'
			and r.payload->>'check_block_id' = e.payload->>'check_block_id'
			and coalesce(r.payload->>'commit_sha', '') in ('', e.payload->>'commit_sha')) as withdrawn
	from effects e, clear_authorized a
	where e.seq < a.seq and e.type = 'result.recorded' and e.payload->>'verdict' = 'fail'
)
select jsonb_build_object(
	'close', (select jsonb_build_object('event_id', id, 'sequence', seq) from closed where not personal_done),
	'personal_close', (select jsonb_build_object('event_id', id, 'sequence', seq) from closed where personal_done),
	'close_was_root', coalesce((select root from closed), false),
	'previous_verified_root_close_seq', coalesce((select max(v.seq) from closes v, closed c
		where v.root and not v.personal_done and v.seq < c.seq), 0),
	'root_start_fence_seq', coalesce((select max(seq) from edits where type = 'issue.closed'
		or moved and not (daemon and status = 'in_progress')), 0),
	'invalid_root_move_seq', coalesce((select max(seq) from edits where moved
		and not (status in ('backlog', 'icebox', 'triage') or status = 'todo' and (person or controller or daemon))), 0),
	'close_clear', (select jsonb_build_object('event_id', id, 'sequence', seq) from clear_authorized),
	'todo', (select jsonb_build_object('event_id', id, 'sequence', seq) from todo),
	'failures', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
		from failures where not withdrawn),
	'withdrawn_failures', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
		from failures where withdrawn),
	'retractions', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq) from retractions),
	'reached_stops', (select jsonb_agg(jsonb_build_object('event_id', id, 'sequence', seq) order by seq)
		from effects where type = 'issue.stopped')
)
