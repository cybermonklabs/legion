package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// widenedShape is the content element of a block of typ whose children break its own rule and keep
// block+, the wider rule the shipped manifest declares for a requirement, check, plan task and
// reading, read from listVersion and created by no version.
func widenedShape(typ string) pmdoc.Element {
	return pmdoc.Element{Kind: pmdoc.ContentElement, Block: typ, Name: string(pmdoc.BlockContentBlocks)}
}

// stubRoom is the room a bare document's page apply check reads (roomFacts): its required version
// and the content shapes it holds.
type stubRoom struct {
	required int
	held     map[pmdoc.Element]bool
}

func (r stubRoom) requiredVersion() int { return r.required }

func (r stubRoom) holdsShape(e pmdoc.Element) bool { return r.held[e] }

func (r stubRoom) contentSince() int {
	highest := 0
	for e := range r.held {
		if versions, declared := e.ContentVersions(); declared {
			highest = max(highest, versions.Since)
		}
	}
	return highest
}
