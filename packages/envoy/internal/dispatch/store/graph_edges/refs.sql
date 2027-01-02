-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, null::text
  from refs;
