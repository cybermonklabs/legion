package docupload

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// heldAsk is a stored question that breaks its content rule and that an upload leaves as it is.
type heldAsk struct {
	block   *pmdoc.Node
	text    string
	standIn string
}

// withoutBrokenAsks puts a question of one letter in the place of each stored question that breaks
// its content rule and stands unchanged in text. The editor's code reads no question of their text.
func (r reader) withoutBrokenAsks(text string) (string, []heldAsk) {
	top, ok := r.document()
	if !ok {
		return text, nil
	}
	var held []heldAsk
	for index, block := range top.blocks {
		if !pmdoc.TypeWaitsOnPerson(block.Type) || pmdoc.AskContentError(block) == nil {
			continue
		}
		stored := top.text[top.places[index].Start:top.places[index].End]
		at := strings.Index("\n\n"+text+"\n", "\n\n"+stored+"\n")
		if at < 0 {
			continue
		}
		first, _, _ := strings.Cut(stored, "\n")
		ask := heldAsk{block: block, text: stored, standIn: first + "\nz\n" + stored[strings.LastIndexByte(stored, '\n')+1:]}
		text = text[:at] + ask.standIn + text[at+len(stored):]
		held = append(held, ask)
	}
	return text, held
}

func (a heldAsk) putBack(reading *doctext.Reading) {
	for index, block := range reading.Blocks {
		if block.Type != a.block.Type || block.ID() != a.block.ID() {
			continue
		}
		reading.Blocks[index] = a.block
		written := reading.Written
		if written == nil {
			return
		}
		at := written.Starts[index]
		written.Markdown = written.Markdown[:at] + a.text + written.Markdown[at+len(a.standIn):]
		for later := index + 1; later < len(written.Starts); later++ {
			written.Starts[later] += len(a.text) - len(a.standIn)
		}
		return
	}
}
