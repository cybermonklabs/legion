with made as (
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
	values
		('ask', $1::text, 'ask', 'project', 'live', '{}', '2026-11-16T09:00:00Z', '{"kind":"user","id":"alice"}', 0, 'CORE'),
		('person', 'alice', 'person', 'project', 'live', '{}', '2026-11-16T09:00:00Z', '{"kind":"user","id":"alice"}', 0, null),
		('session', 'session-stored', 'session', 'project', 'live', '{}', '2026-11-16T09:00:00Z', '{"kind":"user","id":"alice"}', 0, null)
	on conflict (kind, id) do nothing
	returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select stated.from_kind, stated.from_id, stated.kind, stated.to_kind, stated.to_id,
       '2026-11-16T09:00:00Z'::timestamptz, '{"kind":"user","id":"alice"}'::jsonb, 0, true
from (values
	(1, 'ask', $1::text, 'anchored_to', 'artifact', $2::text),
	(2, 'ask', $1::text, 'owned_by', 'artifact', $2::text),
	(3, 'ask', $1::text, 'shaped', 'block', $2::text || '#b1'),
	(4, 'ask', $1::text, 'visibility', 'value', 'project'),
	(5, 'ask', $1::text, 'state', 'value', 'live'),
	(6, 'ask', $1::text, 'project', 'value', 'CORE'),
	(7, 'ask', $1::text, 'authored_by', 'person', 'alice'),
	(8, 'ask', $1::text, 'followed_by', 'session', 'session-stored'),
	(9, 'person', 'alice', 'visibility', 'value', 'project'),
	(10, 'person', 'alice', 'state', 'value', 'live'),
	(11, 'session', 'session-stored', 'visibility', 'value', 'project'),
	(12, 'session', 'session-stored', 'state', 'value', 'live')
) stated (ordinal, from_kind, from_id, kind, to_kind, to_id)
left join made on made.kind = stated.from_kind and made.id = stated.from_id
where stated.to_kind <> 'value' or made.id is not null
order by stated.ordinal
