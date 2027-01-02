-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_blocks
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null::bigint, null::text
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  -- `offset 0` keeps the test a probe of the node's primary key for each row, whatever the statistics say.
  select 'block', d.node_address, 'part_of', 'artifact', a.ref_key, d.created_at, null::bigint, null::text
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind = 'block' and exists (
    select 1 from graph_nodes node
    where node.kind = d.node_kind and node.id = d.node_address and node.state <> 'gone'
    offset 0)
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null::bigint, null::text
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null::bigint, null::text
  from message_blocks b where b.position is not null
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null::bigint, null::text
  from ask_blocks b where b.position is not null;
