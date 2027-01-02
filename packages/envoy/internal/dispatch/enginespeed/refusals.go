package main

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// tellRefusals says for each block of the newest version that the engine does not read by itself, in
// kinds of nodes alone, where the block that it reads differs from the one that it writes.
func tellRefusals(engine *mdengine.Engine, h *history) {
	s := h.newest
	if s == nil {
		tell("UNREAD", field{"doc", h.doc})
		return
	}
	for index := range s.tops {
		text := s.text(index)
		tellRefusal(engine, h.doc, index, s.tree.Children[index], text, s.notesOf(text))
	}
	refused := 0
	for index, ch := range h.changes {
		if refused < 2 && tellRefusal(engine, h.doc, 10000+index, ch.is, ch.new, ch.stored.notesOf(ch.new)) {
			refused++
		}
	}
}

func tellRefusal(engine *mdengine.Engine, doc, index int, stored *pmdoc.Node, text string, notes []string) bool {
	read := func(text string) (writtenPart, error) {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
		if err != nil {
			return writtenPart{}, err
		}
		return got.Parts[0], nil
	}
	first, err := read(text)
	if err == nil && first.Same {
		return false
	}
	about := []field{{"doc", doc}, {"block", index}, {"kind", wordOf(stored.Type)}, {"bytes", len(text)}}
	if err != nil {
		tell("REFUSED", append(about, field{"how", word("error")}, field{"memory", errors.Is(err, mdengine.ErrMemoryLimit)}, field{"time", errors.Is(err, mdengine.ErrCPULimit)}, field{"request", errors.Is(err, mdengine.ErrRequestLimit)})...)
		return true
	}
	if first.Open {
		tell("REFUSED", append(about, field{"how", word("open")})...)
		return true
	}
	blocks := blocksOf(first.Content)
	tell("REFUSED", append(about, field{"how", word("reads_otherwise")}, field{"blocks", len(blocks)}, field{"written", len(first.Markdown)})...)
	second, err := read(first.Markdown)
	if err != nil {
		tell("SECOND", field{"doc", doc}, field{"block", index}, field{"how", word("error")})
		return true
	}
	again := blocksOf(second.Content)
	tell("SECOND", field{"doc", doc}, field{"block", index}, field{"same", second.Same}, field{"blocks", len(again)}, field{"written", len(second.Markdown)}, field{"same_text", second.Markdown == first.Markdown})
	a, b := &pmdoc.Node{Type: "doc", Children: blocks}, &pmdoc.Node{Type: "doc", Children: again}
	tellDifference(doc, index, a, b, 0)
	tellDifference(doc, index, stored, blocks[0], 100)
	return true
}

// tellDifference goes down to the first node in which two trees differ and tells each step's kind.
func tellDifference(doc, index int, a, b *pmdoc.Node, depth int) {
	if a.Equal(b) {
		tell("EQUAL", field{"doc", doc}, field{"block", index}, field{"depth", depth})
		return
	}
	tell("DOWN", field{"doc", doc}, field{"block", index}, field{"depth", depth}, field{"kind", wordOf(a.Type)}, field{"other", wordOf(b.Type)}, field{"children", len(a.Children)}, field{"others", len(b.Children)}, field{"bytes", len(a.Text)}, field{"other_bytes", len(b.Text)})
	for at := range min(len(a.Children), len(b.Children)) {
		if !a.Children[at].Equal(b.Children[at]) {
			tell("AT", field{"doc", doc}, field{"block", index}, field{"depth", depth}, field{"place", at})
			for beside := max(0, at-1); beside <= at+1; beside++ {
				for name, side := range []*pmdoc.Node{a, b} {
					if beside < len(side.Children) {
						one := side.Children[beside]
						tell("BESIDE", field{"doc", doc}, field{"block", index}, field{"place", beside}, field{"other", name == 1}, field{"kind", wordOf(one.Type)}, field{"marks", wordOf(marksOf(one))}, field{"bytes", len(one.Text)}, field{"ends", wordOf(shapeOf(one.Text[max(0, len(one.Text)-4):]))})
					}
				}
			}
			tellDifference(doc, index, a.Children[at], b.Children[at], depth+1)
			return
		}
	}
	if a.Type == "text" && b.Type == "text" {
		tell("FIRST", field{"doc", doc}, field{"block", index}, field{"shape", wordOf(shapeOf(a.Text))}, field{"marks", wordOf(marksOf(a))})
		tell("OTHER", field{"doc", doc}, field{"block", index}, field{"shape", wordOf(shapeOf(b.Text))}, field{"marks", wordOf(marksOf(b))})
	}
	tell("DIFFERS", field{"doc", doc}, field{"block", index}, field{"where", wordOf(firstDifference(a, b))})
}

func marksOf(n *pmdoc.Node) string {
	out := make([]string, len(n.Marks))
	for index, mark := range n.Marks {
		out[index] = mark.Type
	}
	return strings.Join(append(out, "end"), " ")
}

var shapes = map[rune]string{
	' ': "space", '\n': "newline", '\t': "tab", '\u00a0': "nbsp", '.': "dot", ',': "comma", ':': "colon", ';': "semicolon",
	'*': "star", '_': "underscore", '`': "tick", '[': "open bracket", ']': "close bracket", '(': "open paren", ')': "close paren",
	'<': "less", '>': "greater", '~': "tilde", '\\': "backslash", '|': "pipe", '/': "slash", '@': "at", '&': "ampersand",
	'#': "hash", '-': "minus", '+': "plus", '=': "equals", '!': "bang", '?': "question", '"': "quote", '\'': "apostrophe", '$': "dollar", '{': "open brace", '}': "close brace",
}

// shapeOf names the punctuation at a text's beginning and only the class of every other character.
func shapeOf(text string) string {
	var out []string
	for _, char := range text {
		name, known := shapes[char]
		switch {
		case known:
		case unicode.IsDigit(char):
			name = "digits"
		case unicode.IsLetter(char):
			name = "letters"
		case unicode.IsSpace(char):
			name = "blank"
		default:
			name = "mark"
		}
		if len(out) > 0 && out[len(out)-1] == name && !known {
			continue
		}
		if len(out) == 8 {
			break
		}
		out = append(out, name)
	}
	return strings.Join(append(out, "end"), " ")
}

// whyRefused gives how the block that the engine makes of a change differs from the one that its text
// reads as, and whether the Go copy takes the same change.
func whyRefused(engine *mdengine.Engine, op string, block *pmdoc.Node, text string, change changedBlock) (why, where string, goTakes bool) {
	change.Uncut = true
	change.Block, change.Markdown = blockJSON(block), text
	got, err := ask(engine, request{Op: op, Blocks: []changedBlock{change}})
	if err != nil {
		return "an error: " + err.Error(), "", false
	}
	first := got.Parts[0]
	if op == "upload blocks" {
		next := changedText(text, change.Changes)
		for _, label := range change.Footnotes {
			next += "\n\n[^" + label + "]: z"
		}
		goTakes = goReader{}.read(next, newClock()).err == nil
	}
	if first.Same {
		return "the change makes several blocks", "", goTakes
	}
	if first.Open {
		return "the block stays open", "", goTakes
	}
	blocks := blocksOf(first.Content)
	if op == "edit blocks" {
		_, is := pmdoc.ReadBackBlockPair(block, blocks[0], pmdoc.ReadBackBlock)
		goTakes = is.Read == nil && is.Shape == nil
	}
	got, err = ask(engine, request{Op: "upload", Parts: []part{{Markdown: first.Markdown, Footnotes: change.Footnotes}}})
	if err != nil {
		return "an error: " + err.Error(), "", goTakes
	}
	again := blocksOf(got.Parts[0].Content)
	one, second := &pmdoc.Node{Type: "doc", Children: blocks}, &pmdoc.Node{Type: "doc", Children: again}
	return firstDifference(one, second), around(one, second), goTakes
}

// around shows the nodes beside the first difference of two trees.
func around(a, b *pmdoc.Node) string {
	for at := range min(len(a.Children), len(b.Children)) {
		if a.Children[at].Equal(b.Children[at]) {
			continue
		}
		if len(a.Children[at].Children) > 0 && len(b.Children[at].Children) > 0 {
			return around(a.Children[at], b.Children[at])
		}
		show := func(n *pmdoc.Node) string {
			out := ""
			for index := max(0, at-1); index < min(len(n.Children), at+3); index++ {
				one := n.Children[index]
				out += fmt.Sprintf(" %s:%s%q", one.Type, marksOf(one), one.Text)
			}
			return out
		}
		return "first" + show(a) + "\n    then" + show(b)
	}
	return fmt.Sprintf("%d children against %d", len(a.Children), len(b.Children))
}
