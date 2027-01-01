package pmdoc

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryLinkOfABlockSaysWhatItIs(t *testing.T) {
	t.Parallel()
	links := LinkKinds()
	if len(links) == 0 {
		t.Fatal("the block schema has no attribute that links to a block, so nothing was compared")
	}
	for _, problem := range statements.KindRefusals(statements.Kinds{Links: links}) {
		t.Error(problem)
	}
}
