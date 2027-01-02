-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_issue_components
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null::bigint, null::text
  from issue_component_members m join issue_components c using (issue_key);
