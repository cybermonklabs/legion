-- 20270102090001_messages_left_graph_edges.up.sql: graph_edges loses its two parts over the message tables, and its part of
-- blocks loses the blocks of messages. The comment of each message has the same edges. The columns and the grants stay.
--
-- The change of a view waits for each open read of it, and later reads wait behind it, so a try gives up after three seconds
-- and the runner tries again.
set local lock_timeout = '3s';

create or replace view graph_edges
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select * from graph_edges_refs
  union all
  select * from graph_edges_block_refs
  union all
  select * from graph_edges_comment_block_refs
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
  select * from graph_edges_blocks
  union all
  select * from graph_edges_tuples;

drop view graph_edges_message_block_refs, graph_edges_messages;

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
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null::bigint, null::text
  from ask_blocks b where b.position is not null;
