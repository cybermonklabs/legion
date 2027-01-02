-- The graph can hold claim plan nodes once their type exists.
insert into public.graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'claim_plan', 'supertag', 'project', 'live', '{}', now(), '{"id": "work-records", "kind": "system"}', 0);

insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'supertag', 'claim_plan', base.attribute, 'value', base.held, now(), '{"id": "work-records", "kind": "system"}', 0, true
from (values ('state', 'live'), ('visibility', 'project')) as base(attribute, held)
order by base.attribute;
