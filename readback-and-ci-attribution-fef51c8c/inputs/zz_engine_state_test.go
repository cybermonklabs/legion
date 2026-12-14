package pmdoc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
)

// A throwaway probe, never committed: does an engine call that answers an error (a render of a
// tree 1000 deep, which V8 answers "Maximum call stack size exceeded") change what a later read of
// the same isolate answers? Run alone and serially, every call takes the one isolate the first made.

func zzCalloutsInQuotes(levels int) string {
	quotes := strings.Repeat("> ", levels-expectedMaxTypedNesting)
	return quotes + strings.ReplaceAll(nestedCallouts(expectedMaxTypedNesting), "\n", "\n"+quotes)
}

func zzChain(textLevel int) *Node {
	text := &Node{Type: "text", Text: "a", Marks: []Mark{{
		Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"nested": crafted.NestedValue(expectedMaxMarkAttrNesting)}},
	}}}
	node := &Node{Type: "paragraph", Children: []*Node{text}}
	for range textLevel - 2 {
		node = &Node{Type: "blockquote", Children: []*Node{node}}
	}
	return &Node{Type: "doc", Children: []*Node{node}}
}

func TestZZEngineStateAfterAnEngineError(t *testing.T) {
	md := zzCalloutsInQuotes(expectedMaxNesting)
	readers := blockMarkdownReaders()
	read := func(phase string, n int) {
		for _, reader := range readers {
			failed, first := 0, ""
			for range n {
				if _, err := reader.parse(md); err != nil {
					failed++
					if first == "" {
						first = err.Error()
					}
				}
			}
			t.Logf("PROBE %s: %s: %d of %d failed; first: %.300s", phase, reader.name, failed, n, first)
		}
	}
	read("fresh", 5)
	for round := 1; round <= 3; round++ {
		_, err := Render(zzChain(expectedMaxTreeDepth))
		t.Logf("PROBE render %d deep, round %d: %v", expectedMaxTreeDepth, round, err)
		read(fmt.Sprintf("after deep render %d", round), 3)
	}
	_, err := Render(zzChain(expectedMaxTreeDepth / 2))
	t.Logf("PROBE render %d deep: %v", expectedMaxTreeDepth/2, err)
	read("after a render that succeeds", 3)
}
