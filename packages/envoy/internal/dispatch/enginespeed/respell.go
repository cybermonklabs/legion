package main

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// own gives stored blocks as the engine reads and writes them, each by itself, since a document that
// the engine wrote holds that text and not the one that the Go copy wrote.
type own struct {
	engine *mdengine.Engine
	known  map[string]ownBlock
	seen   int
	spelt  int
	read   map[string]int
	kept   map[string]int
}

type ownBlock struct {
	block *pmdoc.Node
	text  string
}

func newOwn(engine *mdengine.Engine) *own {
	return &own{engine: engine, known: map[string]ownBlock{}, read: map[string]int{}, kept: map[string]int{}}
}

func (o *own) block(block *pmdoc.Node, text string, notes []string) ownBlock {
	key := strings.Join(notes, "\x00") + "\x01" + text
	if known, ok := o.known[key]; ok {
		return known
	}
	o.seen++
	out := ownBlock{block, text}
	got, err := ask(o.engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
	if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
		o.kept[block.Type]++
		o.known[key] = out
		return out
	}
	out = ownBlock{blocksOf(got.Parts[0].Content)[0], got.Parts[0].Markdown}
	if out.text != text {
		o.spelt++
	}
	if where := firstDifference(block, out.block); where != "" {
		o.read[where]++
	}
	o.known[key] = out
	return out
}

func (o *own) subject(s *subject) *subject {
	blocks, texts := make([]*pmdoc.Node, len(s.tops)), make([]string, len(s.tops))
	for index := range s.tops {
		text := s.text(index)
		one := o.block(s.tree.Children[index], text, s.notesOf(text))
		blocks[index], texts[index] = one.block, one.text
	}
	return subjectFrom(blocks, texts)
}

// change gives a change of a document that the Go copy wrote in the document that the engine writes.
func (o *own) change(ch realChange, stored *subject) realChange {
	next := o.block(ch.is, ch.new, ch.stored.notesOf(ch.new))
	ch.stored = stored
	ch.was, ch.old = stored.tree.Children[ch.block], stored.text(ch.block)
	ch.is, ch.new = next.block, next.text
	return ch
}

func (o *own) changes(all []realChange) []realChange {
	stored := map[*subject]*subject{}
	out := make([]realChange, len(all))
	for index, ch := range all {
		if stored[ch.stored] == nil {
			stored[ch.stored] = o.subject(ch.stored)
		}
		out[index] = o.change(ch, stored[ch.stored])
	}
	return out
}

func (o *own) tell(doc int) {
	tell("OWN", field{"doc", doc}, field{"blocks", o.seen}, field{"spelled_otherwise", o.spelt})
	for _, found := range []struct {
		name  string
		count map[string]int
	}{{"read_otherwise", o.read}, {"not_read_alone", o.kept}} {
		for where, count := range found.count {
			tell("OWN", field{"doc", doc}, field{"what", word(found.name)}, field{"where", wordOf(where)}, field{"blocks", count})
		}
	}
}

// firstDifference names the kind of node and the part of it in which two readings of a block first
// differ.
func firstDifference(a, b *pmdoc.Node) string {
	if a.Equal(b) {
		return ""
	}
	if a.Type != b.Type {
		return a.Type + " against " + b.Type
	}
	for index := range min(len(a.Children), len(b.Children)) {
		if where := firstDifference(a.Children[index], b.Children[index]); where != "" {
			return where
		}
	}
	marks := func(n *pmdoc.Node) []string {
		out := make([]string, len(n.Marks))
		for index, mark := range n.Marks {
			out[index] = mark.Type
		}
		slices.Sort(out)
		return out
	}
	switch {
	case len(a.Children) != len(b.Children):
		return "the number of blocks in a " + a.Type
	case a.Text != b.Text:
		return "the text in a " + a.Type
	case !slices.Equal(marks(a), marks(b)):
		return "the marks of a " + a.Type
	}
	if name := otherAttribute(a, b); name != "" {
		return "the " + name + " of a " + a.Type
	}
	for index := range a.Marks {
		if !reflect.DeepEqual(a.Marks[index], b.Marks[index]) {
			return "the mark " + a.Marks[index].Type
		}
	}
	return "an attribute of a " + a.Type
}

func otherAttribute(a, b *pmdoc.Node) string {
	attributes := func(n *pmdoc.Node) map[string]any {
		var out struct{ Attrs map[string]any }
		bare := *n
		bare.Children, bare.Marks = nil, nil
		check(json.Unmarshal(blockJSON(&bare), &out))
		return out.Attrs
	}
	own, other := attributes(a), attributes(b)
	for _, name := range slices.Sorted(maps.Keys(own)) {
		if name != pmdoc.BlockIDAttr && !reflect.DeepEqual(own[name], other[name]) {
			return name
		}
	}
	return ""
}
