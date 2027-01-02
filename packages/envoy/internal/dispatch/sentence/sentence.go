// Package sentence finds the sentences of a document: where one ends, and which of them an accepted suggestion changed.
//
// A sentence stands in one line of one block: a hard break, a line of code and the end of a text block end it too. No
// stop inside code or HTML ends one. Words without a letter, such as a number between two stops, are no sentence of
// their own beside others: they belong to the next one, or at the end of the line to the last.
package sentence

import (
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// After gives the text of after from the first sentence that an accept changed to the last, and the empty string where
// nothing of them is left. The accept made after from before, and changed no text outside place, a range of before.
// For an inserted suggestion before and after are one document, and place holds its words.
//
// It compares the two documents by their text and not by their positions, since an accept can add cells to a table in
// front of the place.
func After(before, after *pmdoc.Node, place pmdoc.Range) string {
	was, now := read(before), read(after)
	from, to := offsets(before, place)
	beside := span{from, to}
	if strings.TrimSpace(was.text[from:to]) == "" {
		beside = was.beside(beside)
	}
	changed := was.around(beside)
	from, to = min(from, changed.from), max(to, changed.to)+len(now.text)-len(was.text)
	left := now.text[from:to]
	from += len(left) - len(strings.TrimLeftFunc(left, unicode.IsSpace))
	left = strings.TrimSpace(left)
	if left == "" {
		return ""
	}
	return now.write(now.around(span{from, from + len(left)}))
}

func offsets(doc *pmdoc.Node, place pmdoc.Range) (from, to int) {
	position := 0
	var count func(node *pmdoc.Node)
	count = func(node *pmdoc.Node) {
		if shown, held := words(node); held {
			from += bytesBefore(node, shown, place.From-position)
			to += bytesBefore(node, shown, place.To-position)
		}
		if len(node.Children) == 0 {
			position += pmdoc.Size(node)
			return
		}
		position++
		for _, child := range node.Children {
			count(child)
		}
		position++
	}
	for _, block := range doc.Children {
		count(block)
	}
	return from, to
}

func bytesBefore(node *pmdoc.Node, shown string, at int) int {
	switch {
	case node.Type == "text":
		offset, _ := text.DisplayByte16(shown, at)
		return offset
	case at > 0:
		return len(shown)
	}
	return 0
}

func words(node *pmdoc.Node) (shown string, held bool) {
	if node.Type == "text" {
		return node.Text, true
	}
	switch attrs := node.Attrs.Core.(type) {
	case pmdoc.HTMLAttrs:
		return attrs.Value.Value(), true
	case pmdoc.HardbreakAttrs:
		return " ", attrs.IsInline.Value()
	}
	return "", false
}

type span struct{ from, to int }

func (s span) meets(o span) bool { return s.from < o.to && o.from < s.to }

type line struct {
	span
	opens string
}

const (
	lineBreak  = "\n"
	blockBreak = "\n\n"
)

type reading struct {
	text, codeMasked string
	lines            []line
}

func read(doc *pmdoc.Node) reading {
	var r reading
	var written, masked strings.Builder
	opens := blockBreak
	add := func(part string, code bool) {
		if opens != "" {
			r.lines = append(r.lines, line{span: span{written.Len(), written.Len()}, opens: opens})
			opens = ""
		}
		written.WriteString(part)
		if code {
			part = strings.Repeat("x", len(part))
		}
		masked.WriteString(part)
		r.lines[len(r.lines)-1].to = written.Len()
	}
	var visit func(node *pmdoc.Node, code bool)
	visit = func(node *pmdoc.Node, code bool) {
		shown, held := words(node)
		switch {
		case held && code:
			for index, part := range strings.Split(shown, lineBreak) {
				if index > 0 {
					written.WriteString(lineBreak)
					masked.WriteString(lineBreak)
					opens = lineBreak
				}
				add(part, true)
			}
		case held:
			add(shown, node.Type == "html" || pmdoc.HasMark(node, "inlineCode"))
		case node.Type == "hardbreak" && opens == "":
			opens = lineBreak
		case len(node.Children) > 0:
			opens = blockBreak
			for _, child := range node.Children {
				visit(child, node.Type == "code_block" || node.Type == "frontmatter")
			}
			opens = blockBreak
		}
	}
	visit(doc, false)
	r.text, r.codeMasked = written.String(), masked.String()
	return r
}

func (r reading) beside(space span) span {
	before, first := r.lineOf(space.from-1), r.lineOf(space.from)
	last, next := r.lineOf(space.to-1), r.lineOf(space.to)
	wide := space
	if before >= 0 && (first == before || first < 0 || space.from == space.to) {
		start := r.lines[before].from
		if words := strings.TrimRightFunc(r.text[start:space.from], unicode.IsSpace); words != "" {
			wide.from = start + len(words) - 1
		}
	}
	if next >= 0 && (last == next || last < 0 || space.from == space.to) {
		end := r.lines[next].to
		if words := strings.TrimLeftFunc(r.text[space.to:end], unicode.IsSpace); words != "" {
			wide.to = end - len(words) + 1
		}
	}
	return wide
}

func (r reading) lineOf(at int) int {
	return slices.IndexFunc(r.lines, func(each line) bool { return each.from <= at && at < each.to })
}

func (r reading) around(place span) span {
	for _, each := range r.lines {
		if !each.meets(place) {
			continue
		}
		for _, sentence := range r.sentences(each) {
			if sentence.meets(place) {
				place = span{min(place.from, sentence.from), max(place.to, sentence.to)}
			}
		}
	}
	return place
}

func (r reading) sentences(within line) []span {
	var found []span
	start, word, last, letters := -1, -1, within.from, false
	for index, char := range r.codeMasked[within.from:within.to] + " " {
		index += within.from
		if !unicode.IsSpace(char) {
			if word < 0 {
				word = index
			}
			if start < 0 {
				start = index
			}
			letters = letters || unicode.IsLetter(char)
			continue
		}
		if word < 0 {
			continue
		}
		last = index
		if letters && Ends(r.codeMasked[word:index]) {
			found = append(found, span{start, index})
			start, letters = -1, false
		}
		word = -1
	}
	switch {
	case start < 0:
	case !letters && len(found) > 0:
		found[len(found)-1].to = last
	default:
		found = append(found, span{start, last})
	}
	return found
}

func (r reading) write(place span) string {
	var written strings.Builder
	for _, each := range r.lines {
		if !each.meets(place) {
			continue
		}
		if written.Len() > 0 {
			written.WriteString(each.opens)
		}
		written.WriteString(r.text[max(each.from, place.from):min(each.to, place.to)])
	}
	return written.String()
}
