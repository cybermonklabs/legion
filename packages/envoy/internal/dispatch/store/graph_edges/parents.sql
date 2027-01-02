-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_parents
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null::bigint, null::text
  from issues where parent_key is not null
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null::bigint, null::text
  from artifacts where issue_key is not null;
