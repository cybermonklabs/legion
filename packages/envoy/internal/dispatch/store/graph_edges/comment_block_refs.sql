-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_comment_block_refs
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, null::text
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null;
