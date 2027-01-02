-- Last written by 20270102035200_graph_edges_parts.
create or replace view graph_edges_messages
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null::bigint, null::text
  from messages where in_reply_to is not null
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null::bigint, null::text
  from messages m where m.replies_to_block is not null;
