-- 20270102065013_graph_edges_without_links.up.sql: graph_edges answers no link of a text any more.
--
-- text_links holds those links, and every read of them goes there. What is left of graph_edges is what graph_ties
-- answers, so the view reads graph_ties and follows each later change of it.
--
-- No request reads the view. Only the census of the release before does, and it then counts no link of a text there. The
-- change reads and writes no row, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create or replace view public.graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)
  with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind from public.graph_ties;
