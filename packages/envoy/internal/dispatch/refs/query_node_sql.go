package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// QueryNodeSQL is true of the graph_nodes row aliased node while it is the query node of the
// artifacts row aliased artifact (graphstore.QueryNode): the artifact's own node, at its ref_key,
// carrying the supertag query. It is the one SQL of that test, kept in refs, which docs, api and
// graphcensus all import, so that every statement that joins or tests a document's query node reads
// this one.
func QueryNodeSQL(node, artifact string) string {
	return `(` + node + `.kind = '` + graphstore.KindArtifact + `' and ` + node + `.id = ` + artifact + `.ref_key and ` +
		node + `.supertag = '` + graphstore.SupertagQuery + `')`
}
