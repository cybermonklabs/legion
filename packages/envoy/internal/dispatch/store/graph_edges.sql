-- Written by 20261231202300_graph_edges_block_membership, 20270102035200_graph_edges_parts.
create or replace view graph_edges
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select * from graph_edges_refs
  union all
  select * from graph_edges_block_refs
  union all
  select * from graph_edges_comment_block_refs
  union all
  select * from graph_edges_message_block_refs
  union all
  select * from graph_edges_ask_block_refs
  union all
  select * from graph_edges_parents
  union all
  select * from graph_edges_issue_links
  union all
  select * from graph_edges_issue_components
  union all
  select * from graph_edges_components
  union all
  select * from graph_edges_asks
  union all
  select * from graph_edges_comments
  union all
  select * from graph_edges_messages
  union all
  select * from graph_edges_blocks
  union all
  select * from graph_edges_tuples;
