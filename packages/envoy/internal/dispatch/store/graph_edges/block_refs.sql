-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq, null::text
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null;
