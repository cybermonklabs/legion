package store

// GraphEdgesView is the view this build reads in place of graph_edges, created by migration
// 20261203125611_graph_edges_store_class. A later change that changes the view creates a view of
// its own name and points this constant at it; graph_edges stays as 20261125163554 left it for the
// release before.
const GraphEdgesView = "graph_edges_20261203125611"
