package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

func TestEveryLinkOfADecisionSaysWhatItIs(t *testing.T) {
	t.Parallel()
	attributes, _ := pmdoc.BlockTypeAttributes(decisionType)
	values := pmdoc.BlockValues{}
	for _, attribute := range attributes {
		values[attribute.Name] = "dispatch://CORE-1/ask/11111111-1111-4111-8111-111111111111"
	}
	var links []string
	for _, tie := range writtenTies("one", &pmdoc.Node{Type: decisionType, Attrs: pmdoc.Attrs{Block: values}}, attributes) {
		links = append(links, tie.Kind)
	}
	if len(links) == 0 {
		t.Fatal("a decision with every attribute set has no link, so nothing was compared")
	}
	for _, problem := range statements.KindRefusals(statements.Kinds{Links: links}) {
		t.Error(problem)
	}
}
