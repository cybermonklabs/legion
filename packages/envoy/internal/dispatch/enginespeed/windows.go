package main

import (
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
	textblock *pmdoc.Node
	start     int
	inner     span
	written   span
	starts    bool
	ends      bool
	nested    bool
	changes   []oneChange
}

type inside struct {
	Starts bool `json:"starts"`
	Ends   bool `json:"ends"`
	Nested bool `json:"nested"`
}

// windowsFrom is the size in bytes of a block from which its changes are handed over in windows.
var windowsFrom = smallBlock

const (
	// tried is how many blanks are looked at on each side of a change.
	tried = 64
	// wordsBeside is how many letters beside a blank are looked for in the text.
	wordsBeside = 24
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

// paragraphsIn gives the paragraphs of a block, or only the one that holds the position.
func paragraphsIn(block *pmdoc.Node, position int) []*paragraphAt {
	var out []*paragraphAt
	var walk func(node *pmdoc.Node, at int, inCell bool)
	walk = func(node *pmdoc.Node, at int, inCell bool) {
		if node.Type == "paragraph" {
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

// asItIs says whether the character before the byte is one that is written as it is anywhere.
func asItIs(char rune, before string) bool {
	switch {
	case unicode.IsLetter(char), char >= '0' && char <= '9':
		return true
	case char == '.' || char == ')':
		return before != "" && !strings.ContainsRune("0123456789wW", rune(before[len(before)-1]))
	}
	return strings.ContainsRune(" ,;/'\"(", char)
}

// wordsAt is the stretch around a blank whose letters are all written as they are.
func wordsAt(text string, at int, within span) span {
	out := span{at, at + 1}
	for out.from > within.from && at-out.from < wordsBeside {
		char, size := utf8.DecodeLastRuneInString(text[within.from:out.from])
		if !asItIs(char, text[within.from:out.from-size]) {
			break
		}
		out.from -= size
	}
	for out.to < within.to && out.to-at < wordsBeside {
		char, size := utf8.DecodeRuneInString(text[out.to:within.to])
		if !asItIs(char, text[:out.to]) {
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
func blanks(text string, from, step int, yield func(at int) bool) {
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
		seen++
		if !yield(at) {
			return
		}
	}
}

// border is one place in a paragraph's letters and in the text of its block.
type border struct{ inner, written int }

// fromTree looks in the text for the words around a blank of the paragraph.
func (p *paragraphAt) fromTree(text string, from, step int) (found border, ok bool) {
	blanks(p.flat, from, step, func(at int) bool {
		plain, is := p.plainAt(at)
		if !is || plain.to-plain.from < 3 {
			return true
		}
		key := wordsAt(p.flat, at, span{plain.from + 1, plain.to - 1})
		if key.to-key.from < 5 {
			return true
		}
		if place, lone := once(text, p.flat[key.from:key.to]); lone {
			found, ok = border{at, place + at - key.from}, true
		}
		return !ok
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
	blanks(text, from, step, func(at int) bool {
		key := wordsAt(text, at, line)
		if key.to-key.from < 5 {
			return true
		}
		words := text[key.from:key.to]
		if _, lone := once(text, words); !lone {
			return true
		}
		var holds *paragraphAt
		for _, one := range all {
			if !strings.Contains(one.flat, words) {
				continue
			}
			if holds != nil {
				return true
			}
			holds = one
		}
		if holds == nil {
			return true
		}
		place, lone := once(holds.flat, words)
		if !lone {
			return true
		}
		plain, is := holds.plainAt(place)
		if !is || place <= plain.from || place+len(words) >= plain.to {
			return true
		}
		p, found = holds, border{place + at - key.from, at}
		return false
	})
	return p, found
}

// opening is where the paragraph begins in the text, if it begins with words.
func (p *paragraphAt) opening(text string) (border, bool) {
	plain, is := p.plainAt(0)
	if !is {
		return border{}, false
	}
	if char, _ := utf8.DecodeRuneInString(p.flat); !asItIs(char, "") || char == ' ' {
		return border{}, false
	}
	key := wordsAt(p.flat, 0, span{0, plain.to})
	if key.to < 5 {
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

func (e *edges) close(text string, nested bool, first, last bool) bool {
	if e.p.inCell && !(first && last) {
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
	if given.change.Uncut || len(given.text) < windowsFrom {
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
		if !ok {
			return nil
		}
		first, last := e.first, e.last
		if !e.ends {
			last = border{last.inner + 1, last.written + 1}
		}
		w := &window{textblock: e.p.node, start: e.p.start, inner: span{first.inner, last.inner}, written: span{first.written, last.written}, starts: e.starts, ends: e.ends, nested: nested, changes: []oneChange{change}}
		if before := len(out) - 1; before >= 0 && out[before].written.to > w.written.from {
			if !out[before].join(w) {
				return nil
			}
			continue
		}
		out = append(out, w)
	}
	for _, w := range out {
		w.count(given.text, ascii, op)
	}
	return out
}

// join takes a later window that begins before this one ends.
func (w *window) join(next *window) bool {
	if w.textblock != next.textblock || next.inner.to < w.inner.to || next.written.to < w.written.to {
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
	p := paragraphOf(w.textblock, w.start, false)
	w.inner = span{p.unitsAt(w.inner.from), p.unitsAt(w.inner.to)}
	if !ascii {
		from := units(text[:w.written.from])
		w.written = span{from, from + units(text[w.written.from:w.written.to])}
	}
	by := w.written.from
	if op == "edit blocks" {
		by = w.start + w.inner.from - 1
	}
	w.changes = slices.Clone(w.changes)
	for index := range w.changes {
		w.changes[index].From -= by
		w.changes[index].To -= by
	}
}

// given is the window as a block of its own.
func (w *window) given(whole blockGiven) changedBlock {
	from, to := w.written.from, w.written.to
	if !isASCII(whole.text) {
		from, to = bytesAt(whole.text, from, to)
	}
	paragraph := &pmdoc.Node{Type: "paragraph", Children: cutRuns(w.textblock, placeAt(w.textblock, w.inner.from), placeAt(w.textblock, w.inner.to))}
	return changedBlock{
		Block: blockJSON(paragraph), Markdown: whole.text[from:to], Changes: w.changes, Footnotes: whole.change.Footnotes,
		PieceOnly: true, Inside: &inside{w.starts, w.ends, w.nested},
	}
}

// moved gives a piece of the window its place in the block.
func (w *window) moved(p cutPiece) cutPiece {
	p.Start = w.start
	p.Inner = rangeOf{p.Inner.From + w.inner.from, p.Inner.To + w.inner.from}
	p.Written = rangeOf{p.Written.From + w.written.from, p.Written.To + w.written.from}
	return p
}
