// Package sentence finds the sentences of a document: where one ends, and which of them an accepted suggestion changed.
//
// A sentence stands in one line of one block: a hard break, a line break in the text, such as one of code, and the end
// of a text block end it too. No stop inside code or HTML ends one, and no stop with a closing quotation mark or bracket
// behind it where the next letter or digit is a small letter, as in "The port (see below.) closes." Words without a
// letter, such as a number between two stops, are no sentence of their own beside others: they belong to the next one,
// or at the end of the line to the last.
package sentence

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// After gives the text of after from the first sentence that an accept changed to the last, and the empty string where
// the accept took words and changed no sentence that is left, or changed white space with no sentence beside it. The
// accept made after from before, and changed no text outside place, a range of before. For an inserted suggestion before
// and after are one document, and place holds its words.
//
// A sentence is unchanged where it stands outside the place and was a sentence there before. A rule that reads the place
// alone would miss the sentences that the accept joins. Where only characters that nobody can see went or came and no
// sentence changed, the nearest sentence on each side counts, in the line of that end of the place.
//
// It compares the two documents by their text and not by their positions, since an accept can add cells to a table in
// front of the place.
func After(before, after *pmdoc.Node, place pmdoc.Range) string {
	was, now := read(before), read(after)
	from, to := offsets(before, place)
	grown := len(now.text) - len(was.text)
	moved := func(sentence span) span {
		if sentence.from >= to {
			return span{sentence.from + grown, sentence.to + grown}
		}
		return sentence
	}
	stood := map[span]bool{}
	for _, each := range was.lines {
		for _, sentence := range each.sentences {
			if sentence.to <= from || sentence.from >= to {
				stood[moved(sentence)] = true
			}
		}
	}
	var changed []span
	for _, each := range now.lines {
		for _, sentence := range each.sentences {
			if !stood[sentence] {
				changed = append(changed, sentence)
			}
		}
	}
	if len(changed) == 0 && !seen(was.text[from:to]) {
		for _, sentence := range was.beside(span{from, to}) {
			changed = append(changed, moved(sentence))
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return now.write(span{changed[0].from, changed[len(changed)-1].to})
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
	opens     string
	code      bool
	sentences []span
}

const (
	lineBreak  = "\n"
	blockBreak = "\n\n"
)

type reading struct {
	text  string
	lines []line
}

func read(doc *pmdoc.Node) reading {
	var r reading
	var written, masked strings.Builder
	opens := blockBreak
	add := func(part string, code, unbroken bool) {
		if opens != "" {
			r.lines = append(r.lines, line{span: span{written.Len(), written.Len()}, opens: opens, code: code})
			opens = ""
		}
		written.WriteString(part)
		if unbroken {
			part = asOneWord(part)
		}
		masked.WriteString(part)
		r.lines[len(r.lines)-1].to = written.Len()
	}
	var visit func(node *pmdoc.Node, code bool)
	visit = func(node *pmdoc.Node, code bool) {
		shown, held := words(node)
		switch {
		case node.Type == "text":
			unbroken := pmdoc.HasMark(node, "inlineCode")
			for index, part := range strings.Split(shown, lineBreak) {
				if index > 0 {
					written.WriteString(lineBreak)
					masked.WriteString(lineBreak)
					opens = lineBreak
				}
				add(part, code, unbroken)
			}
		case held:
			add(shown, code, node.Type == "html")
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
	r.text = written.String()
	codeMasked := masked.String()
	for index, each := range r.lines {
		switch {
		case !seen(r.text[each.from:each.to]):
		case each.code:
			r.lines[index].sentences = []span{each.span}
		default:
			r.lines[index].sentences = cut(r.text, codeMasked, each.span)
		}
	}
	return r
}

func asOneWord(part string) string {
	mask := []byte(strings.Repeat("x", len(part)))
	for at, char := range part {
		if text.Unseen(char) {
			clear(mask[at : at+utf8.RuneLen(char)])
		}
	}
	return string(mask)
}

func (r reading) beside(space span) []span {
	if len(r.lines) == 0 {
		return nil
	}
	first, last := r.lineAt(space.from), r.lineAt(space.to-1)
	if r.lines[last].to < space.to {
		last++
	}
	var beside []span
	for _, sentence := range r.lines[first].sentences {
		if sentence.to <= space.from {
			beside = []span{sentence}
		}
	}
	for _, sentence := range r.lines[last].sentences {
		if sentence.from >= space.to {
			return append(beside, sentence)
		}
	}
	return beside
}

func (r reading) lineAt(at int) int {
	index := 0
	for index+1 < len(r.lines) && r.lines[index+1].from <= at {
		index++
	}
	return index
}

func seen(part string) bool {
	return strings.ContainsFunc(part, func(r rune) bool { return !text.Unseen(r) })
}

func cut(shown, codeMasked string, within span) []span {
	var found []span
	start, word, last, letters, closed := -1, -1, within.from, false, false
	for index, char := range codeMasked[within.from:within.to] + " " {
		index += within.from
		if !unicode.IsSpace(char) {
			if word < 0 {
				word = index
			}
			if start < 0 && !text.Unseen(char) {
				start = index
			}
			letters = letters || unicode.IsLetter(char)
			if next, _ := utf8.DecodeRuneInString(shown[index:]); closed && (unicode.IsLetter(next) || unicode.IsDigit(next)) {
				closed = false
				if unicode.IsLower(next) {
					start, letters = found[len(found)-1].from, true
					found = found[:len(found)-1]
				}
			}
			continue
		}
		if word < 0 {
			continue
		}
		last = index
		ending := strings.TrimRightFunc(codeMasked[word:index], text.Unseen)
		if letters && Ends(ending) {
			found = append(found, span{start, index})
			start, letters, closed = -1, false, strings.TrimRight(ending, ClosingMarks) != ending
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
