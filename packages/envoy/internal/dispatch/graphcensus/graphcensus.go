// Package graphcensus compares the graph's tables with the rows that they are copied from, and
// copies or takes back what differs. The server's start reads here the copies that it owes before
// it writes a graph intent, the block index roll and the decisions step of package docs repair the
// graph with it, and an operator runs it with the subcommands census, graph-copies and
// backfill-graph-store.
package graphcensus

const applicationName = "envoy-dispatch census --store"
