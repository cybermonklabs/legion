// Package graphcensus compares the graph's tables with the rows that they are copied from, and
// writes nothing. The server's start reads here the copies that it owes before it writes a graph
// intent, and an operator runs it with the subcommand census.
package graphcensus

const applicationName = "envoy-dispatch census --store"
