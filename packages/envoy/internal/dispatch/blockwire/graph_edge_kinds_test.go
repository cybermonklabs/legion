package blockwire

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryGraphEdgeKindSaysWhatItIs(t *testing.T) {
	t.Parallel()
	for _, problem := range statements.KindRefusals(statements.Kinds{Links: GraphEdgeKinds}) {
		t.Error(problem)
	}
}
