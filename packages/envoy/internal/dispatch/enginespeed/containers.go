package main

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// holder is a typed block taken as a document of its own: the blocks in it, whose Markdown stands in
// its own as it is, and the lines before and after them.
type holder struct {
	sub        *subject
	head, foot string
	content    string
}

// holdersFrom is the size in bytes of a typed block from which a change is looked for inside it.
var holdersFrom = smallBlock

type held struct {
	reader string
	block  *pmdoc.Node
}

var holders sync.Map

var contents = sync.OnceValue(func() map[string]string {
	var schema struct {
		Types []struct{ Name, Content string } `json:"types"`
	}
	check(json.Unmarshal(pmdoc.SchemaJSON(), &schema))
	out := map[string]string{}
	for _, kind := range schema.Types {
		out[kind.Name] = kind.Content
	}
	return out
})

// holderOf finds where the blocks of a typed block stand in its text. It stands for the places that
// the server stores with a document's text, so its time does not count.
func holderOf(r reader, block *pmdoc.Node, text string, notes []string) *holder {
	if len(text) < holdersFrom || !strings.HasPrefix(text, ":::") {
		return nil
	}
	key := held{r.name(), block}
	if known, ok := holders.Load(key); ok {
		return known.(*holder)
	}
	found := findHolder(r, block, text, notes)
	if _, is := r.(engineReader); is && found != nil {
		for index := range found.sub.tops {
			know(found.sub.text(index), true)
		}
	}
	holders.Store(key, found)
	return found
}

func findHolder(r reader, block *pmdoc.Node, text string, notes []string) *holder {
	h := &holder{sub: &subject{tree: &pmdoc.Node{Type: "doc", Children: block.Children}, tops: r.inside(block, text, notes)}, content: contents()[block.Type]}
	if len(h.sub.tops) == 0 {
		return nil
	}
	first, last := h.sub.tops[0].from, h.sub.tops[len(h.sub.tops)-1].to
	if !strings.HasPrefix(text[last:], "\n") {
		return nil
	}
	h.head, h.foot = text[:first], text[last+1:]
	inner := text[first : last+1]
	for index := range h.sub.tops {
		h.sub.tops[index].from -= first
		h.sub.tops[index].to -= first
		if index > 0 && inner[h.sub.tops[index-1].to:h.sub.tops[index].from] != "\n\n" {
			return nil
		}
	}
	if opensADocument(inner) || !strings.HasSuffix(h.head, "\n") {
		return nil
	}
	h.sub.rendered = &pmdoc.RenderedDocument{Tree: h.sub.tree, Markdown: inner}
	h.sub.index()
	h.sub.notes, h.sub.within = notes, true
	return h
}

// inside gives where each block of a typed block stands in its text, or nothing if the text is not
// the one that the reader writes.
func (goReader) inside(block *pmdoc.Node, text string, notes []string) []span {
	for _, label := range notes {
		text += "\n\n[^" + label + "]: z"
	}
	tree, _, _, err := pmdoc.ParseWritten(text, nil)
	if err != nil || len(tree.Children) == 0 || len(tree.Children[0].Children) != len(block.Children) {
		return nil
	}
	rendered, offsets, _, err := pmdoc.RenderWithLayout(tree)
	if err != nil || !strings.HasPrefix(rendered+"\n", text) {
		return nil
	}
	at := make(map[string]span, len(offsets))
	for _, offset := range offsets {
		at[offset.ID] = span{offset.From, offset.To}
	}
	var out []span
	for _, child := range tree.Children[0].Children {
		place, ok := at[child.ID()]
		if !ok || child.ID() == "" {
			return nil
		}
		for place.to > place.from && text[place.to-1] == '\n' {
			place.to--
		}
		out = append(out, place)
	}
	return out
}

func (r engineReader) inside(block *pmdoc.Node, text string, _ []string) []span {
	if len(block.Children) == 0 {
		return nil
	}
	got, err := ask(r.engine, request{Op: "write", Doc: blockJSON(&pmdoc.Node{Type: "doc", Children: block.Children})})
	if err != nil {
		return nil
	}
	head := strings.IndexByte(text, '\n') + 1
	if head == 0 || !strings.HasPrefix(text[head:], got.Markdown+"\n") {
		return nil
	}
	lines := lineStarts(got.Markdown)
	var out []span
	for index, line := range got.Lines {
		end := len(got.Markdown)
		if index+1 < len(got.Lines) {
			end = lines[got.Lines[index+1]]
		}
		out = append(out, span{head + lines[line], head + len(strings.TrimRight(got.Markdown[:end], "\n"))})
	}
	return out
}

// opensADocument says whether the text reads otherwise as the start of a document than inside a block.
func opensADocument(text string) bool {
	return strings.HasPrefix(text, "\ufeff") || opensWithDashes(text)
}

// beginsWithFEFF says whether a block's letters begin with the sign that a reader drops at the start of a
// document. The engine writes it as a reference there alone, so a block that was written by itself has other
// letters than the same block has inside another one.
func beginsWithFEFF(block *pmdoc.Node) bool {
	for len(block.Children) > 0 {
		block = block.Children[0]
	}
	return strings.HasPrefix(block.Text, "\ufeff")
}

func kindsOf(blocks []*pmdoc.Node) []string {
	out := make([]string, len(blocks))
	for index, block := range blocks {
		out[index] = block.Type
	}
	return out
}

// holds says whether the typed block may hold the blocks, as far as its content says so for any number.
func (h *holder) holds(blocks []*pmdoc.Node) bool {
	if h.content == "block+" {
		return true
	}
	return h.content == "paragraph+" && !slices.ContainsFunc(blocks, func(block *pmdoc.Node) bool { return block.Type != "paragraph" })
}

// upload makes the change of the typed block's text from the changed parts of the blocks in it.
func (h *holder) upload(r reader, block *pmdoc.Node, next string, letterFrom int, skip string, c *clock) (writtenBlock, int, bool) {
	inner, before := strings.CutPrefix(next, h.head)
	inner, after := strings.CutSuffix(inner, h.foot)
	if !before || !after || !strings.HasSuffix(inner, "\n") || opensADocument(inner) || strings.TrimSpace(inner) == "" {
		return writtenBlock{}, 0, false
	}
	got := h.sub.uploadParts(r, inner, letterFrom, skip, c)
	if got.err != nil || got.whole != "" || len(got.blocks) == 0 || beginsWithFEFF(got.blocks[0]) {
		return writtenBlock{}, 0, false
	}
	if !h.holds(got.blocks) && !slices.Equal(kindsOf(got.blocks), kindsOf(block.Children)) {
		return writtenBlock{}, 0, false
	}
	out := writtenBlock{cut: true, pieces: got.pieces}
	c.part("put together", func() {
		whole := *block
		whole.Children = got.blocks
		out.block, out.text = &whole, h.head+strings.Join(got.texts, "\n\n")+"\n"+h.foot
	})
	return out, got.cut, true
}

// afterAList says whether the typed block now begins with another list and stands after a list: in the
// whole document such a list takes the other bullet.
func (s *subject) afterAList(block int, next *pmdoc.Node) bool {
	return block > 0 && isList(s.tree.Children[block-1]) && len(next.Children) > 0 && isList(next.Children[0]) &&
		(len(s.tree.Children[block].Children) == 0 || next.Children[0] != s.tree.Children[block].Children[0])
}

// changeInside makes a change of a typed block in the blocks of it that the change touches.
func changeInside(engine *mdengine.Engine, op string, given blockGiven, notes []string, c *clock) (writtenBlock, bool) {
	if given.change.uncut {
		return writtenBlock{}, false
	}
	h := holderOf(engineReader{engine}, given.block, given.text, notes)
	if h == nil {
		return writtenBlock{}, false
	}
	if op == "upload blocks" {
		next := changedText(given.text, given.change.Changes)
		if !slices.Equal(colonLines(strings.Split(given.text, "\n")), colonLines(strings.Split(next, "\n"))) {
			return writtenBlock{}, false
		}
		out, _, ok := h.upload(engineReader{engine}, given.block, next, standsFrom, "", c)
		return out, ok
	}
	at := 1
	first, last := given.change.ends()
	for index, child := range given.block.Children {
		size := sizeOf(child)
		if first > at && last < at+size {
			change := given.change.moved(-at)
			got, err := changeBlock(engine, op, child, h.sub.text(index), change, c)
			if err != nil || got.text == "" || opensADocument(got.text) && index == 0 || beginsWithFEFF(got.block) {
				return writtenBlock{}, false
			}
			whole := *given.block
			out := writtenBlock{block: &whole, cut: true, pieces: got.pieces}
			c.part("put together", func() {
				whole.Children = slices.Clone(whole.Children)
				whole.Children[index] = got.block
				out.text = h.head + h.sub.withText(index, got.text) + h.foot
			})
			return out, true
		}
		at += size
	}
	return writtenBlock{}, false
}
