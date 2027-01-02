package main

import (
	"regexp"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ruleSigns is how a reader writes a rule at each place. A block that no change reaches keeps its stored
// text, and a change can put it first in the document or put another block before it. And a typed block's
// first block is read as the first of a document, and is not the first of one.
type ruleSigns struct{ first, later, firstWithin, laterWithin string }

// spell writes the rules among the blocks of a document, or of a typed block, as their places ask.
func (signs ruleSigns) spell(blocks []*pmdoc.Node, texts []string, within bool) {
	first, later := signs.first, signs.later
	if within {
		first, later = signs.firstWithin, signs.laterWithin
	}
	for index, block := range blocks {
		switch {
		case block.Type != "hr":
		case index == 0:
			texts[index] = first
		default:
			texts[index] = later
		}
	}
}

// rules is the Go copy's writing. It writes a document's first rule by what follows it, so an upload that
// puts one there is read as a whole.
func (goReader) rules() ruleSigns { return ruleSigns{"***", "---", "---", "---"} }

const everyRule = "***\n\nz\n\n***\n\n:::callout{#c1 kind=\"note\" title=\"\"}\n***\n\nz\n\n***\n:::"

var (
	ruleLine   = regexp.MustCompile(`(?m)^(?:\*{3,}|-{3,}|_{3,})$`)
	rulesAsked sync.Map
)

// rules asks the engine once how it writes a rule at each place.
func (r engineReader) rules() ruleSigns {
	if known, ok := rulesAsked.Load(r.engine); ok {
		return known.(ruleSigns)
	}
	signs := askForRules(r.engine)
	rulesAsked.Store(r.engine, signs)
	return signs
}

func askForRules(engine *mdengine.Engine) ruleSigns {
	got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: everyRule, Whole: true}}})
	check(err)
	signs := ruleLine.FindAllString(got.Parts[0].Markdown, -1)
	if len(signs) != 4 {
		panic("the engine writes other rules than it was given")
	}
	return ruleSigns{signs[0], signs[1], signs[2], signs[3]}
}
