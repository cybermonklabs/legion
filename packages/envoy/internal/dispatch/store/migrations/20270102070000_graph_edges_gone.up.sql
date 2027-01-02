-- 20270102070000_graph_edges_gone.up.sql: graph_ties answers the edges that no text states, and text_links the others.
--
-- Until now the view repeated graph_ties for the release before, whose census still read it. No release at or above the
-- rollback floor reads it.
set local lock_timeout = '500ms';
-- legion-envoy-vRELEASE_THREE stopped using graph_edges.
drop view public.graph_edges;
