package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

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
	given  map[string]spelling
	// before holds the texts of the blocks that no replayed version changed, which keep the spelling
	// of the Go copy.
	before map[string]bool
	gos    int
}

// spelling is a stored block as the engine reads and writes it, under a checksum of its text and its
// footnotes, or nothing but that checksum if the engine does not read the block by itself.
type spelling struct {
	Key      string            `json:"key"`
	Markdown string            `json:"markdown,omitempty"`
	Content  []json.RawMessage `json:"content,omitempty"`
}

type ownBlock struct {
	block *pmdoc.Node
	text  string
}

func newOwn(engine *mdengine.Engine, given map[string]spelling, h *history) *own {
	o := &own{engine: engine, known: map[string]ownBlock{}, read: map[string]int{}, kept: map[string]int{}, given: given, before: map[string]bool{}}
	if h.last != nil && !h.respelled {
		for index := range h.last.tops {
			o.before[h.last.text(index)] = true
		}
	}
	return o
}

func spellingKey(text string, notes []string, before string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(before+"\x02"+strings.Join(notes, "\x00")+"\x01"+text)))
}

// firstList is the list with which a block begins, or nothing.
func firstList(block *pmdoc.Node) *pmdoc.Node {
	for !isList(block) {
		if isText(block) || len(block.Children) == 0 {
			return nil
		}
		block = block.Children[0]
	}
	return block
}

// listsBefore gives for each block the line of a list of its own that must stand before it when it is
// written by itself, since of two lists side by side the writer gives the second one another marker.
func listsBefore(blocks []*pmdoc.Node, text func(int) string) []string {
	out := make([]string, len(blocks))
	last := ""
	for index, block := range blocks {
		first := firstList(block)
		if first != nil && first.Type == last {
			out[index] = "+ z"
			if first.Type == "ordered_list" {
				out[index] = "1. z"
				if dotted.MatchString(text(index)) {
					out[index] = "1) z"
				}
			}
		}
		last = ""
		if isList(block) && out[index] == "" {
			last = block.Type
		}
	}
	return out
}

var dotted = regexp.MustCompile(`^\d+\.`)

func spell(engine *mdengine.Engine, key, text string, notes []string, before string) spelling {
	first := 0
	if before != "" {
		text, first = before+"\n\n"+text, 1
	}
	got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
	if err != nil || !got.Parts[0].Same || len(got.Parts[0].Content) != first+1 {
		return spelling{Key: key}
	}
	written := got.Parts[0].Markdown
	return spelling{Key: key, Markdown: written[startOfLine(written, lineStarts(written), got.Parts[0].Lines[first]):], Content: got.Parts[0].Content[first:]}
}

// spellAll prints the spelling of each block that the counted changes need, for the runs that time
// them. Its output holds texts of documents.
func spellAll(engine *mdengine.Engine, instances int, histories []*history) {
	type wanted struct {
		key, text string
		notes     []string
		before    string
	}
	asked := make(chan wanted)
	var workers sync.WaitGroup
	var mu sync.Mutex
	out := bufio.NewWriter(os.Stdout)
	for range instances {
		workers.Go(func() {
			for one := range asked {
				line, err := json.Marshal(version{Spelling: new(spell(engine, one.key, one.text, one.notes, one.before))})
				check(err)
				mu.Lock()
				_, err = out.Write(append(line, '\n'))
				mu.Unlock()
				check(err)
			}
		})
	}
	seen := map[string]bool{}
	want := func(text string, notes []string, before string) {
		if key := spellingKey(text, notes, before); !seen[key] {
			seen[key] = true
			asked <- wanted{key, text, notes, before}
		}
	}
	all := func(s *subject) {
		before := listsBefore(s.tree.Children, s.text)
		for index := range s.tops {
			want(s.text(index), s.notesOf(s.text(index)), before[index])
		}
	}
	for _, h := range histories {
		for _, p := range h.pairs {
			all(p.older)
			all(p.newer)
		}
		if h.every {
			continue
		}
		changes, _ := h.counted()
		stored := map[*subject]bool{}
		for _, ch := range changes {
			want(ch.new, ch.stored.notesOf(ch.new), ch.before())
			if stored[ch.stored] {
				continue
			}
			stored[ch.stored] = true
			all(ch.stored)
		}
	}
	close(asked)
	workers.Wait()
	check(out.Flush())
}

// before is the line of a list that must stand before the changed block when it is written by itself.
func (ch realChange) before() string {
	blocks := slices.Clone(ch.stored.tree.Children)
	blocks[ch.block] = ch.is
	return listsBefore(blocks, func(index int) string {
		if index == ch.block {
			return ch.new
		}
		return ch.stored.text(index)
	})[ch.block]
}

func (o *own) block(block *pmdoc.Node, text string, notes []string, before string) ownBlock {
	key := spellingKey(text, notes, before)
	if known, ok := o.known[key]; ok {
		return known
	}
	o.seen++
	out := ownBlock{block, text}
	got, ok := o.given[key]
	if !ok {
		got = spell(o.engine, key, text, notes, before)
	}
	if got.Content == nil {
		o.kept[block.Type]++
		o.known[key] = out
		return out
	}
	out = ownBlock{blocksOf(got.Content)[0], got.Markdown}
	know(out.text, true)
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
	before := listsBefore(s.tree.Children, s.text)
	for index := range s.tops {
		text := s.text(index)
		if o.before[text] {
			blocks[index], texts[index] = s.tree.Children[index], text
			o.gos++
			continue
		}
		one := o.block(s.tree.Children[index], text, s.notesOf(text), before[index])
		blocks[index], texts[index] = one.block, one.text
	}
	return subjectFrom(blocks, texts)
}

// change gives a change of a document that the Go copy wrote in the document that the engine writes.
func (o *own) change(ch realChange, stored *subject) realChange {
	next := ownBlock{ch.is, ch.new}
	if o.before[ch.old] {
		ch.goWrote = true
		was := ch
		was.is, was.new = ch.was, ch.old
		ch.goSpelled = o.block(ch.was, ch.old, ch.stored.notesOf(ch.old), was.before()).text != ch.old
	} else {
		next = o.block(ch.is, ch.new, ch.stored.notesOf(ch.new), ch.before())
	}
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
	tell("OWN", field{"doc", doc}, field{"blocks", o.seen}, field{"spelled_otherwise", o.spelt}, field{"left_to_the_go_copy", o.gos})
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

func attributesOf(n *pmdoc.Node) map[string]any {
	var out struct{ Attrs map[string]any }
	bare := *n
	bare.Children, bare.Marks = nil, nil
	check(json.Unmarshal(blockJSON(&bare), &out))
	return out.Attrs
}

func otherAttribute(a, b *pmdoc.Node) string {
	own, other := attributesOf(a), attributesOf(b)
	for _, name := range slices.Sorted(maps.Keys(own)) {
		if name != pmdoc.BlockIDAttr && !reflect.DeepEqual(own[name], other[name]) {
			return name
		}
	}
	return ""
}
