package blockwire

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryGraphEdgeKindSaysWhatItIs(t *testing.T) {
	t.Parallel()
	links := slices.DeleteFunc(slices.Clone(GraphEdgeKinds), func(kind string) bool {
		return slices.ContainsFunc(RenamedEdges, func(edge RenamedEdge) bool { return edge.Old == kind })
	})
	for _, problem := range statements.KindRefusals(statements.Kinds{Links: links}) {
		t.Error(problem)
	}
}
