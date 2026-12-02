-- 20261129152640 makes the view graph_edge_links and restates graph_edges (20261125163554,
-- including its ask arms: node_kind is null on asks and ask_followers and the tuple arm's three
-- ask projections). Neither refuses or rewrites a row: a view stores none, and making or replacing
-- one reads no stored row of the tables it names.
select 0;
