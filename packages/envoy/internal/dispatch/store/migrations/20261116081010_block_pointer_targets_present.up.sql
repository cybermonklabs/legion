-- replaces: 20261116081010_block_pointer_targets_present.up.sql sha256:6f1d70d1323cd21c0def737bf0f06865200b072bc2a6cef7925a99c9f390108d
-- replaces: 20261116081010_block_pointer_targets_present.up.sql sha256:345170489f734e0206dcfc4056c4b6f42200bd21061217a5ba7b30fe12406adb
create or replace function block_pointer_targets(from_node text, attribute_name text) returns text[] language sql stable as $$
  select case when attribute.attributes ? 'targets'
              then array(select jsonb_array_elements_text(attribute.attributes->'targets')) end
  from document_blocks source
  join graph_tuples held on held.kind = 'attribute_of' and held.to_kind = 'supertag'
                        and held.to_id = source.type and held.from_kind = 'attribute' and held.asserted
  join graph_nodes attribute on attribute.kind = held.from_kind and attribute.id = held.from_id
                            and attribute.state <> 'gone'
  where source.node_id = $1 and attribute.attributes->>'name' = $2
    and not exists (select 1 from graph_tuples later
                    where later.from_kind = held.from_kind and later.from_id = held.from_id
                      and later.kind = held.kind and later.to_kind = held.to_kind
                      and later.to_id = held.to_id and later.seq > held.seq)
  order by held.seq desc
  limit 1
$$;
