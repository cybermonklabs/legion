-- Last written by 20270102035200_graph_edges_parts.
-- kept for one release: asks-arms
create or replace view graph_edges_asks
  (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null::bigint, null::text
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null::bigint, null::text
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null::bigint, null::text
  from ask_followers
  where node_kind is null;
