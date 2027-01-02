-- 20270101054100_graph_supertags_work_records.up.sql — the types of the work records in the graph.
--
-- A priority, a run of a step, a plan, a milestone and the three records of an attestation become
-- nodes of the graph. Package graphstore writes a node only where the store holds a supertag node with
-- the name of its type, so the seven types stand before the first such node. None of them is a type of
-- block, so the block schema, which the server builds from these nodes, stays as it is. It names no
-- fields of a type: the structs in graphstore/work_records.go do.
insert into public.graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'supertag', named.type, 'supertag', 'project', 'live', '{}', '2027-01-01 05:41:00+00', '{"id": "work-records", "kind": "system"}', 0
from unnest(array['attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step']) as named(type);

insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'supertag', named.type, base.attribute, 'value', base.held, '2027-01-01 05:41:00+00', '{"id": "work-records", "kind": "system"}', 0, true
from unnest(array['attestation', 'attestation_run', 'milestone', 'plan', 'priority', 'pull_request_attestation', 'step']) as named(type)
cross join (values ('state', 'live'), ('visibility', 'project')) as base(attribute, held)
order by named.type, base.attribute;
