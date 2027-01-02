-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_issue_links
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null::bigint, null::text
  from issue_links where kind = 'blocked_by';
