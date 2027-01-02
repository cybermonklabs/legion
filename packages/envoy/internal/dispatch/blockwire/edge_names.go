package blockwire

import "slices"

// EdgeEnds is a pair of node kinds that edges join, from From to To.
type EdgeEnds struct{ From, To string }

// RenamedEdge is an edge between two nodes of the kinds Ends that is named Old and New: the same
// edge, which graph_edges holds under New, and a comment's reply under either.
type RenamedEdge struct {
	Old, New string
	Ends     EdgeEnds
}

// RenamedEdges is every edge with two names. An Old names edges between one pair of ends alone, so
// it says what New and the two ends say. An `answers` needs its comment too: the reply's answers,
// where that is not the head of its thread, tells it from the reply's other `replies_to`. A view
// holds a reply to a comment as a `replies_to` at the head and an `answers` at the comment it
// answers, or as one `replies_to` at that comment.
var RenamedEdges = []RenamedEdge{
	{Old: "blocked_by", New: "needs", Ends: EdgeEnds{From: "issue", To: "issue"}},
	{Old: "depends_on", New: "needs", Ends: EdgeEnds{From: "component", To: "component"}},
	{Old: "child_of", New: "part_of", Ends: EdgeEnds{From: "issue", To: "issue"}},
	{Old: "attached_to", New: "part_of", Ends: EdgeEnds{From: "artifact", To: "issue"}},
	{Old: "answers", New: "replies_to", Ends: EdgeEnds{From: "comment", To: "comment"}},
}

// GraphEdgeEnds is each pair of ends that the graph's own edges of a kind join, each declared once,
// for the kinds of GraphEdgeKinds that a block[] attribute may name edges of too.
var GraphEdgeEnds = map[string][]EdgeEnds{"needs": endsOfNew("needs")}

// NamesBlockEdges is whether the edges a block[] attribute makes, each from a block to a block, may
// be of kind: the ends of an edge tell it from the graph's own edges of its kind, so a kind the
// graph has edges of is one GraphEdgeEnds declares and gives no such pair.
func NamesBlockEdges(kind string) bool {
	if !slices.Contains(GraphEdgeKinds, kind) {
		return true
	}
	ends, declared := GraphEdgeEnds[kind]
	return declared && !slices.Contains(ends, EdgeEnds{From: "block", To: "block"})
}

func endsOfNew(name string) []EdgeEnds {
	var ends []EdgeEnds
	for _, edge := range RenamedEdges {
		if edge.New == name {
			ends = append(ends, edge.Ends)
		}
	}
	return ends
}
