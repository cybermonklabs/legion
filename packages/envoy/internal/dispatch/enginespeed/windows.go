package main

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// window is a stretch of one paragraph, in its stored tree and in its stored text. At each end stands
// the end of the paragraph, or a blank between words whose letters are the same in the tree and in the
// text and stand in the text only once. So no text needs to be read to find it.
type window struct {
	p       *paragraphAt
	inner   span
	written span
	starts  bool
	ends    bool
	nested  bool
	changes []oneChange
	signs   []string
	marks   []string
}

type inside struct {
	Starts bool `json:"starts"`
	Ends   bool `json:"ends"`
	Nested bool `json:"nested"`
	Cell   bool `json:"cell"`
	// Markdown and Block are what is stored of the stretch. An edit brings the block itself.
	Markdown string          `json:"markdown"`
	Block    json.RawMessage `json:"block,omitempty"`
	// Signs are the signs that stand as text in the rest of the paragraph, each with the kind of the
	// character on each side of it. Marks are the kinds of marks there.
	Signs []string `json:"signs"`
	Marks []string `json:"marks"`
}

// windowsFrom is the size in bytes of a block from which its changes are handed over in windows.
var windowsFrom = smallBlock

// moveBorders moves the borders that were found, for a comparison with wrong ones.
var moveBorders func(e *edges, text string, change span, upload bool) bool

const (
	// tried is how many blanks are looked for in the text on each side of a change.
	tried = 128
	// wordsBeside is how many letters beside a blank are looked for in the text.
	wordsBeside = 24
	// shortest is how many bytes of words are enough to look for.
	shortest = 5
)

// paragraphAt is a paragraph of a block and its place.
type paragraphAt struct {
	node   *pmdoc.Node
	start  int
	flat   string
	runs   []run
	inCell bool
	broken bool
}

// run is a text node of a paragraph: where its letters stand in the paragraph's letters.
type run struct {
	at    span
	node  *pmdoc.Node
	units int
}

const leaf = "\ufffc"

func paragraphOf(node *pmdoc.Node, start int, inCell bool) *paragraphAt {
	p := &paragraphAt{node: node, start: start, inCell: inCell}
	var flat strings.Builder
	at := 0
	for _, child := range node.Children {
		text := child.Text
		if child.Type != "text" {
			text = leaf
			p.broken = p.broken || child.Type == "hardbreak"
		}
		p.runs = append(p.runs, run{span{flat.Len(), flat.Len() + len(text)}, child, at})
		flat.WriteString(text)
		at += sizeOf(child)
	}
	p.flat = flat.String()
	p.broken = p.broken || strings.Contains(p.flat, "\n")
	return p
}

// paragraphsIn gives the paragraphs and headings of a block, or only the one that holds the position.
func paragraphsIn(block *pmdoc.Node, position int) []*paragraphAt {
	var out []*paragraphAt
	var walk func(node *pmdoc.Node, at int, inCell bool)
	walk = func(node *pmdoc.Node, at int, inCell bool) {
		if node.Type == "paragraph" || node.Type == "heading" {
			out = append(out, paragraphOf(node, at+1, inCell))
			return
		}
		at++
		for _, child := range node.Children {
			if child.Type == "text" {
				return
			}
			size := sizeOf(child)
			if position < 0 || position > at && position < at+size {
				walk(child, at, strings.HasPrefix(node.Type, "table_"))
			}
			at += size
		}
	}
	walk(block, 0, false)
	return out
}

// unitsAt counts the units of the paragraph's content before a byte of its letters.
func (p *paragraphAt) unitsAt(at int) int {
	index, found := slices.BinarySearchFunc(p.runs, at, func(r run, at int) int { return r.at.from - at })
	if !found {
		index--
	}
	if index < 0 {
		return 0
	}
	one := p.runs[index]
	if one.node.Type != "text" {
		if at > one.at.from {
			return one.units + sizeOf(one.node)
		}
		return one.units
	}
	return one.units + units(one.node.Text[:at-one.at.from])
}

func (p *paragraphAt) byteAt(unit int) int {
	at := placeAt(p.node, unit)
	if at.Run == len(p.runs) {
		return len(p.flat)
	}
	return p.runs[at.Run].at.from + at.Byte
}

// plainAt is the run without marks that holds the byte.
func (p *paragraphAt) plainAt(at int) (span, bool) {
	index, found := slices.BinarySearchFunc(p.runs, at, func(r run, at int) int { return r.at.from - at })
	if !found {
		index--
	}
	if index < 0 || at >= p.runs[index].at.to || p.runs[index].node.Type != "text" || len(p.runs[index].node.Marks) > 0 {
		return span{}, false
	}
	return p.runs[index].at, true
}

// isWord says whether the character is one of a word, a blank or a comma.
func isWord(char rune) bool {
	return unicode.IsLetter(char) || char >= '0' && char <= '9' || char == ' ' || char == ','
}

// wordsAt is the words around a blank.
func wordsAt(text string, at int, within span) span {
	out := span{at, at + 1}
	for out.from > within.from && at-out.from < wordsBeside {
		char, size := utf8.DecodeLastRuneInString(text[within.from:out.from])
		if !isWord(char) {
			break
		}
		out.from -= size
	}
	for out.to < within.to && out.to-at < wordsBeside {
		char, size := utf8.DecodeRuneInString(text[out.to:within.to])
		if !isWord(char) {
			break
		}
		out.to += size
	}
	return out
}

func once(text, key string) (int, bool) {
	at := strings.Index(text, key)
	return at, at >= 0 && strings.LastIndex(text, key) == at
}

// blanks gives the lone blanks of a text from a place on, in one direction.
func blanks(text string, from, step int, yield func(at int) (searched, goOn bool)) {
	seen := 0
	if step > 0 {
		from = max(from, 1)
	} else {
		from = min(from, len(text)-2)
	}
	for at := from; at > 0 && at < len(text)-1 && seen < tried && text[at] != '\n'; at += step {
		if text[at] != ' ' || text[at-1] == ' ' || text[at+1] == ' ' || text[at-1] == '\n' || text[at+1] == '\n' {
			continue
		}
		searched, goOn := yield(at)
		if !goOn {
			return
		}
		if searched {
			seen++
		}
	}
}

// border is one place in a paragraph's letters and in the text of its block.
type border struct{ inner, written int }

// fromTree looks in the text for the words around a blank of the paragraph.
func (p *paragraphAt) fromTree(text string, from, step int) (found border, ok bool) {
	blanks(p.flat, from, step, func(at int) (bool, bool) {
		plain, is := p.plainAt(at)
		if !is {
			return false, true
		}
		key := wordsAt(p.flat, at, plain)
		if key.to-key.from < shortest {
			return false, true
		}
		if place, lone := once(text, p.flat[key.from:key.to]); lone {
			found, ok = border{at, place + at - key.from}, true
		}
		return true, !ok
	})
	return found, ok
}

// fromText looks in the paragraphs for the words around a blank of the text.
func fromText(all []*paragraphAt, text string, from, step int) (p *paragraphAt, found border) {
	line := span{strings.LastIndexByte(text[:min(from+1, len(text))], '\n') + 1, len(text)}
	if step > 0 {
		line.from = strings.LastIndexByte(text[:min(from, len(text))], '\n') + 1
	}
	if end := strings.IndexByte(text[line.from:], '\n'); end >= 0 {
		line.to = line.from + end
	}
	blanks(text, from, step, func(at int) (bool, bool) {
		key := wordsAt(text, at, line)
		if key.to-key.from < shortest {
			return false, true
		}
		words := text[key.from:key.to]
		if _, lone := once(text, words); !lone {
			return true, true
		}
		var holds *paragraphAt
		for _, one := range all {
			if !strings.Contains(one.flat, words) {
				continue
			}
			if holds != nil {
				return true, true
			}
			holds = one
		}
		if holds == nil {
			return true, true
		}
		place, lone := once(holds.flat, words)
		if !lone {
			return true, true
		}
		if plain, is := holds.plainAt(place); !is || place+len(words) > plain.to {
			return true, true
		}
		p, found = holds, border{place + at - key.from, at}
		return true, false
	})
	return p, found
}

// opening is where the paragraph begins in the text, if it begins with words.
func (p *paragraphAt) opening(text string) (border, bool) {
	plain, is := p.plainAt(0)
	if !is {
		return border{}, false
	}
	if char, _ := utf8.DecodeRuneInString(p.flat); !isWord(char) || char == ' ' {
		return border{}, false
	}
	key := wordsAt(p.flat, 0, span{0, plain.to})
	if key.to < shortest {
		return border{}, false
	}
	place, lone := once(text, p.flat[:key.to])
	return border{0, place}, lone
}

// closing is where the paragraph ends in the text. One without a line break is written in one line.
func (p *paragraphAt) closing(text string, written int) (border, bool) {
	if p.broken {
		return border{}, false
	}
	end := strings.IndexByte(text[written:], '\n')
	if end < 0 {
		return border{len(p.flat), len(text)}, true
	}
	return border{len(p.flat), written + end}, true
}

// edges are the two borders around a change, given in the paragraph's letters or in the text.
type edges struct {
	p            *paragraphAt
	first, last  border
	starts, ends bool
}

// close takes the ends of the paragraph where no words stand on a side of the change. Those of a
// heading and of a cell are written otherwise, so no window ends there.
func (e *edges) close(text string, nested bool, first, last bool) bool {
	if (e.p.inCell || e.p.node.Type == "heading") && !(first && last) {
		return false
	}
	if !first {
		e.starts = true
		if nested {
			var ok bool
			if e.first, ok = e.p.opening(text); !ok {
				return false
			}
		}
	}
	if !last {
		e.ends = true
		if !nested {
			e.last = border{len(e.p.flat), len(text)}
			return true
		}
		var ok bool
		e.last, ok = e.p.closing(text, e.first.written)
		return ok
	}
	return true
}

func edgesOfEdit(given blockGiven, change oneChange) (*edges, bool) {
	all := paragraphsIn(given.block, change.From)
	nested := given.block.Type != "paragraph"
	if !nested {
		all = []*paragraphAt{paragraphOf(given.block, 1, false)}
	}
	if len(all) != 1 || change.To-all[0].start > sizeOf(all[0].node)-2 || change.From < all[0].start {
		return nil, false
	}
	e := &edges{p: all[0]}
	from, to := e.p.byteAt(change.From-e.p.start), e.p.byteAt(change.To-e.p.start)
	var first, last bool
	e.first, first = e.p.fromTree(given.text, from-1, -1)
	e.last, last = e.p.fromTree(given.text, to, 1)
	return e, e.close(given.text, nested, first, last)
}

func edgesOfUpload(given blockGiven, all []*paragraphAt, from, to int) (*edges, bool) {
	e := &edges{}
	nested := given.block.Type != "paragraph"
	var before, after *paragraphAt
	before, e.first = fromText(all, given.text, from-1, -1)
	after, e.last = fromText(all, given.text, to, 1)
	switch {
	case before != nil && after != nil && before != after:
		return nil, false
	case before != nil:
		e.p = before
	case after != nil:
		e.p = after
	case !nested:
		e.p = all[0]
	default:
		return nil, false
	}
	if strings.Contains(given.text[from:to], "\n") && nested || !e.close(given.text, nested, before != nil, after != nil) {
		return nil, false
	}
	return e, e.first.written <= from && to <= e.last.written && e.first.inner <= e.last.inner
}

// windowsOf gives the windows that hold the changes of a block, or nothing if one of them stands in
// none.
func windowsOf(given blockGiven, op string) []*window {
	if given.change.uncut || len(given.text) < windowsFrom {
		return nil
	}
	nested := given.block.Type != "paragraph"
	var all []*paragraphAt
	if op == "upload blocks" {
		all = paragraphsIn(given.block, -1)
	}
	var out []*window
	ascii := isASCII(given.text)
	for _, change := range given.change.Changes {
		var e *edges
		var ok bool
		if op == "upload blocks" {
			if len(all) == 0 {
				return nil
			}
			from, to := change.From, change.To
			if !ascii {
				from, to = bytesAt(given.text, from, to)
			}
			e, ok = edgesOfUpload(given, all, from, to)
		} else {
			e, ok = edgesOfEdit(given, change)
		}
		if ok && moveBorders != nil {
			at := span{change.From, change.To}
			if op == "upload blocks" {
				at.from, at.to = bytesAt(given.text, at.from, at.to)
			} else {
				at = span{e.p.byteAt(at.from - e.p.start), e.p.byteAt(at.to - e.p.start)}
			}
			ok = moveBorders(e, given.text, at, op == "upload blocks")
		}
		if !ok {
			return nil
		}
		first, last := e.first, e.last
		if !e.ends {
			last = border{last.inner + 1, last.written + 1}
		}
		w := &window{p: e.p, inner: span{first.inner, last.inner}, written: span{first.written, last.written}, starts: e.starts, ends: e.ends, nested: nested, changes: []oneChange{change}}
		for last := len(out) - 1; last >= 0 && out[last].written.to > w.written.from; last-- {
			if !out[last].join(w) {
				return nil
			}
			w, out = out[last], out[:last]
		}
		out = append(out, w)
	}
	for _, w := range out {
		w.signs, w.marks = w.outside(out, given.text, op)
	}
	for _, w := range out {
		w.count(given.text, ascii, op)
	}
	return out
}

// join takes a later window that begins before this one ends.
func (w *window) join(next *window) bool {
	if w.p.node != next.p.node || next.inner.to < w.inner.to || next.written.to < w.written.to {
		return false
	}
	if next.written.from < w.written.from {
		w.inner.from, w.written.from, w.starts = next.inner.from, next.written.from, next.starts
	}
	w.inner.to, w.written.to, w.ends = next.inner.to, next.written.to, next.ends
	w.changes = append(w.changes, next.changes...)
	return true
}

// count turns the window's places into units, and those of its changes into places in the window.
func (w *window) count(text string, ascii bool, op string) {
	w.inner = span{w.p.unitsAt(w.inner.from), w.p.unitsAt(w.inner.to)}
	if !ascii {
		from := units(text[:w.written.from])
		w.written = span{from, from + units(text[w.written.from:w.written.to])}
	}
	by := w.written.from
	if op == "edit blocks" {
		by = w.p.start + w.inner.from - 1
	}
	w.changes = slices.Clone(w.changes)
	for index := range w.changes {
		w.changes[index].From -= by
		w.changes[index].To -= by
	}
}

// sides are the kinds of characters beside a sign: a letter, a digit, a blank, and any other.
const sides = "a0 ."

func sideOf(char rune) byte {
	switch {
	case char >= '0' && char <= '9':
		return 1
	case unicode.IsSpace(char):
		return 2
	case unicode.IsPunct(char), unicode.IsSymbol(char):
		return 3
	}
	return 0
}

// signs are the signs found in some texts, each with the kind of the character on each side of it.
type signs [utf8.RuneSelf][len(sides) * len(sides)]bool

// in takes the signs of a text, but those that stand from one byte to another.
func (s *signs) in(text string, but span) {
	for at := range len(text) {
		char := text[at]
		if char >= utf8.RuneSelf || char <= ' ' || sideOf(rune(char)) != 3 || at >= but.from && at < but.to {
			continue
		}
		before, after := byte(3), byte(3)
		if at > 0 {
			last, _ := utf8.DecodeLastRuneInString(text[:at])
			before = sideOf(last)
		}
		if at+1 < len(text) {
			next, _ := utf8.DecodeRuneInString(text[at+1:])
			after = sideOf(next)
		}
		s[char][int(before)*len(sides)+int(after)] = true
	}
}

func (s *signs) all() []string {
	out := []string{}
	for char := range s {
		for side, is := range s[char] {
			if is {
				out = append(out, string([]byte{sides[side/len(sides)], byte(char), sides[side%len(sides)]}))
			}
		}
	}
	return out
}

// outside gives the signs and the kinds of marks that stand in the window's paragraph outside the
// window, with the signs that the other windows hold after their changes.
func (w *window) outside(others []*window, text string, op string) ([]string, []string) {
	found, marks := &signs{}, []string{}
	for _, one := range w.p.runs {
		if one.at.from < w.inner.from || one.at.to > w.inner.to {
			for _, mark := range one.node.Marks {
				if !slices.Contains(marks, mark.Type) {
					marks = append(marks, mark.Type)
				}
			}
		}
		if one.node.Type == "text" && !pmdoc.HasMark(one.node, "inlineCode") {
			found.in(one.node.Text, span{w.inner.from - one.at.from, w.inner.to - one.at.from})
		}
	}
	for _, other := range others {
		if other != w {
			for _, change := range other.changes {
				found.in(change.With, span{})
			}
			if op == "upload blocks" {
				found.in(text[other.written.from:other.written.to], span{})
			}
		}
	}
	return found.all(), marks
}

// cut gives the window's stretch of the tree, as a paragraph, and of the text.
func (w *window) cut(text string) (*pmdoc.Node, string) {
	from, to := w.written.from, w.written.to
	if !isASCII(text) {
		from, to = bytesAt(text, from, to)
	}
	return &pmdoc.Node{Type: "paragraph", Children: cutRuns(w.p.node, placeAt(w.p.node, w.inner.from), placeAt(w.p.node, w.inner.to))}, text[from:to]
}
