-- Version 25 can create the task metadata that version 24 reads.
with changed as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '25'::jsonb)
    where kind = 'supertag' and attributes @> '{"block_type":true,"version":24}'
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '25', now(), '{"kind":"system","id":"block-schema-task-form-write"}', 0, null, true
from changed;
