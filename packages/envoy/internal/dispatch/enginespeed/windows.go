package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// window is a stretch of one paragraph, in its stored tree and in its stored text. At each end stands
// the end of the paragraph, or a blank with the same letters beside it in the tree and in the text,
// which stand only once in each. So no text needs to be read to find it.
type window struct {
	p       *paragraphAt
	inner   span
	written span
	starts  bool
	ends    bool
	nested  bool
	changes []oneChange
	outside outside
}

type inside struct {
	Starts bool `json:"starts"`
	Ends   bool `json:"ends"`
	Nested bool `json:"nested"`
	Cell   bool `json:"cell"`
	// Markdown and Block are what is stored of the stretch. An edit brings the block itself.
	Markdown string          `json:"markdown"`
	Block    json.RawMessage `json:"block,omitempty"`
	outside
}

// outside is what stands in the rest of the paragraph. A sign is named with what stands on each side
// of it: a for a letter, 0 for a digit, a blank, the sign of ASCII itself, i for a picture, n for
// another node or the end of the paragraph, and a point for the rest.
type outside struct {
	// Signs counts the signs that stand as text.
	Signs map[string]int `json:"signs"`
	// Slashed counts those that follow a backslash in the stored text, with what stands before it.
	Slashed map[string]int `json:"slashed"`
	// Elsewhere counts those among them that stand in code, and by the sign alone how often it may
	// follow a backslash there for another reason.
	Elsewhere map[string]int `json:"elsewhere"`
	// Brought are the signs that the other stretches bring.
	Brought []string `json:"brought"`
	// Marks are the kinds of marks.
	Marks []string `json:"marks"`
}

// windowsFrom is the size in bytes of a block from which its changes are handed over in windows.
var windowsFrom = smallBlock

// moveBorders moves the borders that were found, for a comparison with wrong ones.
var moveBorders func(e *edges, text string, change span, upload bool) bool

const (
	// tried is how many blanks are looked for in the text on each side of a change.
	tried = 128
	// lettersBeside is how many bytes on each side of a blank are looked for in the text.
	lettersBeside = 24
	// shortest is how many bytes are enough to look for.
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
	values *values
	counts *counts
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
	at, size := 0, 0
	for _, child := range node.Children {
		size += len(child.Text) + len(leaf)
	}
	flat.Grow(size)
	p.runs = make([]run, 0, len(node.Children))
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

// holdsBorder are the marks in whose runs a window may begin or end, where no other mark stands too.
var holdsBorder = []string{"strong", "emphasis", "strike_through", "link"}

// wordsAt is the run that holds the byte, if a window may begin or end in it.
func (p *paragraphAt) wordsAt(at int) (span, bool) {
	index, found := slices.BinarySearchFunc(p.runs, at, func(r run, at int) int { return r.at.from - at })
	if !found {
		index--
	}
	if index < 0 || at >= p.runs[index].at.to || p.runs[index].node.Type != "text" || len(p.runs[index].node.Marks) > 1 ||
		slices.ContainsFunc(p.runs[index].node.Marks, func(mark pmdoc.Mark) bool { return !slices.Contains(holdsBorder, mark.Type) }) {
		return span{}, false
	}
	return p.runs[index].at, true
}

// lettersAt is the letters on both sides of a place, up to some bytes before and after it.
func lettersAt(text string, at int, within span, before, after int) span {
	out := span{max(at-before, within.from), min(at+after, within.to)}
	for out.from < at && !utf8.RuneStart(text[out.from]) {
		out.from++
	}
	for out.to > at && out.to < len(text) && !utf8.RuneStart(text[out.to]) {
		out.to--
	}
	return out
}

// onlyAsText says whether some letters stand once in the paragraph and in no address, title or other
// value that its marks and its leaves hold.
func (p *paragraphAt) onlyAsText(letters string) bool {
	if _, lone := once(p.flat, letters); !lone {
		return false
	}
	holds := func(value string) bool { return strings.Contains(value, letters) }
	return !slices.ContainsFunc(p.held().written, holds) && !slices.ContainsFunc(p.held().code, holds)
}

// values are what the marks and the leaves of a paragraph hold beside its letters. Code is what is
// written in the text as it is.
type values struct{ written, code []string }

// held gives the paragraph's values, read once.
func (p *paragraphAt) held() *values {
	if p.values == nil {
		p.values = valuesOf(p.node)
	}
	return p.values
}

func valuesOf(node *pmdoc.Node) *values {
	out := &values{}
	for _, one := range node.Children {
		for _, mark := range one.Marks {
			switch mark.Type {
			case "strong", "emphasis", "strike_through", "inlineCode":
			default:
				out.written = slices.AppendSeq(out.written, mark.Strings())
			}
		}
		if html, ok := one.Attrs.Core.(pmdoc.HTMLAttrs); ok {
			out.code = append(out.code, html.Value.Value())
		} else if one.Type != "text" {
			for _, value := range attributesOf(one) {
				if text, ok := value.(string); ok {
					out.written = append(out.written, text)
				} else {
					out.written = append(out.written, fmt.Sprint(value))
				}
			}
		}
	}
	return out
}

func once(text, key string) (int, bool) {
	at := strings.Index(text, key)
	return at, at >= 0 && !strings.Contains(text[at+1:], key)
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

// fromTree looks in the text for the letters around a blank of the paragraph.
func (p *paragraphAt) fromTree(text string, from, step int) (found border, ok bool) {
	blanks(p.flat, from, step, func(at int) (bool, bool) {
		words, is := p.wordsAt(at)
		if !is {
			return false, true
		}
		key := lettersAt(p.flat, at, words, lettersBeside, lettersBeside)
		if key.to-key.from < shortest {
			return false, true
		}
		letters := p.flat[key.from:key.to]
		if place, lone := once(text, letters); lone && p.onlyAsText(letters) {
			found, ok = border{at, place + at - key.from}, true
		}
		return true, !ok
	})
	return found, ok
}

// fromText looks in the paragraphs for the letters around a blank of the text. Beside a sign of
// Markdown the text has other letters than the paragraph, so it looks for fewer of them as well, and
// for those on one side. Where no window may begin or end, it goes on through the paragraph.
func fromText(all []*paragraphAt, text string, from, step int) (p *paragraphAt, found border) {
	line := lineAt(text, from, step)
	searches := 0
	blanks(text, from, step, func(at int) (bool, bool) {
		for beside := lettersBeside; beside > shortest; beside /= 2 {
			for _, sides := range [][2]int{{beside, beside}, {beside, 1}, {0, beside}} {
				letters := lettersAt(text, at, line, sides[0], sides[1])
				if letters.to-letters.from < shortest {
					continue
				}
				searches++
				one, place := holderOfLetters(all, text, text[letters.from:letters.to])
				if one == nil {
					continue
				}
				inner := place + at - letters.from
				if words, is := one.wordsAt(place); is && place+letters.to-letters.from <= words.to {
					p, found = one, border{inner, at}
				} else if next, ok := one.fromTree(text, inner, step); ok {
					p, found = one, next
				}
				return true, false
			}
		}
		return true, searches < tried
	})
	return p, found
}

// lineAt is the line of the text around a place, or the one before it if step goes back.
func lineAt(text string, from, step int) span {
	if step < 0 {
		from++
	}
	line := span{strings.LastIndexByte(text[:min(from, len(text))], '\n') + 1, len(text)}
	if end := strings.IndexByte(text[line.from:], '\n'); end >= 0 {
		line.to = line.from + end
	}
	return line
}

// holderOfLetters gives the one paragraph with these letters, and where they stand in it, if the text
// has them once.
func holderOfLetters(all []*paragraphAt, text, letters string) (*paragraphAt, int) {
	var holds *paragraphAt
	for _, one := range all {
		if !strings.Contains(one.flat, letters) {
			continue
		}
		if holds != nil {
			return nil, 0
		}
		holds = one
	}
	if holds == nil || !holds.onlyAsText(letters) {
		return nil, 0
	}
	if _, lone := once(text, letters); !lone {
		return nil, 0
	}
	place, _ := once(holds.flat, letters)
	return holds, place
}

// opening is where the paragraph begins in the text before a border that it holds, or before a place
// in the text alone: where the word with its first letters begins. Without such a place these letters
// must stand in the text only once.
func (p *paragraphAt) opening(text string, next border) (border, bool) {
	if len(p.runs) == 0 || p.runs[0].node.Type != "text" || p.flat[0] == ' ' {
		return border{}, false
	}
	first := p.runs[0].at
	if next.inner > 0 {
		first.to = min(first.to, next.inner)
	}
	letters := p.flat[:lettersAt(p.flat, 0, first, 0, lettersBeside).to]
	from, place, ok := 0, 0, false
	if next.written < 0 {
		if place, ok = once(text, letters); len(letters) < shortest {
			return border{}, false
		}
		from = strings.LastIndexByte(text[:max(place, 0)], '\n') + 1
	} else {
		from = strings.LastIndexByte(text[:next.written], '\n') + 1
		place = strings.Index(text[from:next.written], letters)
		if p.inCell {
			place = strings.LastIndex(text[from:next.written], letters)
		}
		place, ok = place+from, place >= 0
	}
	if !ok {
		return border{}, false
	}
	return border{0, max(from, strings.LastIndexByte(text[:place], ' ')+1)}, true
}

// closing is where the paragraph ends in the text after a border. One without a line break is written
// in one line. A cell ends with the word that has its last letters.
func (p *paragraphAt) closing(text string, last border) (border, bool) {
	if p.broken {
		return border{}, false
	}
	end := len(text)
	if at := strings.IndexByte(text[last.written:], '\n'); at >= 0 {
		end = last.written + at
	}
	if !p.inCell {
		return border{len(p.flat), end}, true
	}
	if len(p.runs) == 0 || p.runs[len(p.runs)-1].node.Type != "text" {
		return border{}, false
	}
	run := p.runs[len(p.runs)-1].at
	key := lettersAt(p.flat, len(p.flat), span{max(run.from, last.inner), run.to}, lettersBeside, 0)
	at := strings.Index(text[last.written:end], p.flat[key.from:key.to])
	if at < 0 {
		return border{}, false
	}
	at += last.written + key.to - key.from
	if blank := strings.IndexByte(text[at:end], ' '); blank >= 0 {
		end = at + blank
	}
	return border{len(p.flat), end}, true
}

// edges are the two borders around a change, given in the paragraph's letters or in the text.
type edges struct {
	p            *paragraphAt
	first, last  border
	starts, ends bool
}

// close takes the ends of the paragraph where no words stand on a side of the change, which begins at
// a place in the text, if that is known. Those of a heading are written otherwise, so no window ends
// there.
func (e *edges) close(text string, nested bool, first, last bool, from int) string {
	if e.p.node.Type == "heading" && !(first && last) {
		return "no_border_in_a_heading"
	}
	if !first {
		e.starts = true
		if nested {
			next, ok := border{0, from}, false
			if last {
				next = e.last
			}
			if e.first, ok = e.p.opening(text, next); !ok {
				return "no_border_before"
			}
		}
	}
	if !last {
		e.ends = true
		if !nested {
			e.last = border{len(e.p.flat), len(text)}
			return ""
		}
		var ok bool
		if e.last, ok = e.p.closing(text, e.first); !ok {
			return "no_border_after"
		}
	}
	return ""
}

const noParagraph = "no_paragraph"

// edgesOfEdit gives the borders around a change of the tree, or why there are none. The earlier window is
// of the change before, which mostly stands in the same paragraph.
func edgesOfEdit(given blockGiven, change oneChange, earlier *window) (*edges, string) {
	nested := given.block.Type != "paragraph"
	var all []*paragraphAt
	switch {
	case earlier != nil && change.From >= earlier.p.start && change.From <= earlier.p.start+sizeOf(earlier.p.node)-2:
		all = []*paragraphAt{earlier.p}
	case nested:
		all = paragraphsIn(given.block, change.From)
	default:
		all = []*paragraphAt{paragraphOf(given.block, 1, false)}
	}
	if len(all) != 1 || change.To-all[0].start > sizeOf(all[0].node)-2 || change.From < all[0].start {
		return nil, noParagraph
	}
	e := &edges{p: all[0]}
	from, to := e.p.byteAt(change.From-e.p.start), e.p.byteAt(change.To-e.p.start)
	var first, last bool
	e.first, first = e.p.fromTree(given.text, from-1, -1)
	e.last, last = e.p.fromTree(given.text, to, 1)
	return e, e.close(given.text, nested, first, last, -1)
}

// movedLeft is the change that makes the same text from a place some bytes further left, if there is
// one. Its end in bytes is given.
func (c oneChange) movedLeft(text string, from, to, by int) (oneChange, bool) {
	for range by {
		if from == 0 || c.With == "" || text[from-1] >= utf8.RuneSelf || text[to-1] >= utf8.RuneSelf || c.With[len(c.With)-1] != text[to-1] {
			return c, false
		}
		c = oneChange{c.From - 1, c.To - 1, text[from-1:from] + c.With[:len(c.With)-1]}
		from, to = from-1, to-1
	}
	return c, true
}

// edgesOfUpload gives the borders around a change of the text, and the change as it stands between
// them, or why there are none.
func edgesOfUpload(given blockGiven, all []*paragraphAt, change oneChange, from, to int) (*edges, oneChange, string) {
	nested := given.block.Type != "paragraph"
	if strings.Contains(given.text[from:to]+change.With, "\n") && nested {
		return nil, change, "a_line_break"
	}
	before, first := fromText(all, given.text, from-1, -1)
	after, last := fromText(all, given.text, to, 1)
	if before == nil && after == nil && nested {
		return nil, change, "no_border"
	}
	if before == nil && after == nil {
		before = all[0]
		return before.around(given, change, from, to, nil, nil)
	}
	why := "no_border"
	if before != nil {
		next := &last
		if after != before {
			next = nil
		}
		e, moved, refused := before.around(given, change, from, to, &first, next)
		if refused == "" {
			return e, moved, ""
		}
		why = refused
	}
	if after != nil && after != before {
		e, moved, refused := after.around(given, change, from, to, nil, &last)
		if refused == "" {
			return e, moved, ""
		}
		if before != nil {
			return nil, change, "two_paragraphs"
		}
		why = refused
	}
	return nil, change, why
}

// around gives the borders in this paragraph around a change of the text, from those that are found.
func (p *paragraphAt) around(given blockGiven, change oneChange, from, to int, first, last *border) (*edges, oneChange, string) {
	e := &edges{p: p}
	if first != nil {
		e.first = *first
	}
	if last != nil {
		e.last = *last
	}
	if why := e.close(given.text, given.block.Type != "paragraph", first != nil, last != nil, from); why != "" {
		return nil, change, why
	}
	if to > e.last.written {
		by := to - e.last.written
		moved, ok := change.movedLeft(given.text, from, to, by)
		if !ok {
			return nil, change, "outside_the_borders"
		}
		change, from, to = moved, from-by, to-by
	}
	if e.first.written > from || e.first.inner > e.last.inner {
		return nil, change, "outside_the_borders"
	}
	return e, change, ""
}

// windowsOf gives the windows that hold the changes of a block, or why one of them stands in none.
func windowsOf(given blockGiven, op string) ([]*window, string) {
	if given.change.uncut || len(given.text) < windowsFrom {
		return nil, "small"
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
		var why string
		if op == "upload blocks" {
			if len(all) == 0 {
				return nil, noParagraph
			}
			from, to := change.From, change.To
			if !ascii {
				from, to = bytesAt(given.text, from, to)
			}
			e, change, why = edgesOfUpload(given, all, change, from, to)
		} else {
			var earlier *window
			if len(out) > 0 {
				earlier = out[len(out)-1]
			}
			e, why = edgesOfEdit(given, change, earlier)
		}
		if why == "" && moveBorders != nil {
			at := span{change.From, change.To}
			if op == "upload blocks" {
				at.from, at.to = bytesAt(given.text, at.from, at.to)
			} else {
				at = span{e.p.byteAt(at.from - e.p.start), e.p.byteAt(at.to - e.p.start)}
			}
			if !moveBorders(e, given.text, at, op == "upload blocks") {
				why = "no_wrong_border"
			}
		}
		if why == "" && e.first.written > e.last.written {
			why = "outside_the_borders"
		}
		if why != "" {
			return nil, why
		}
		first, last := e.first, e.last
		if !e.ends {
			last = border{last.inner + 1, last.written + 1}
		}
		w := &window{p: e.p, inner: span{first.inner, last.inner}, written: span{first.written, last.written}, starts: e.starts, ends: e.ends, nested: nested, changes: []oneChange{change}}
		for last := len(out) - 1; last >= 0 && out[last].written.to > w.written.from; last-- {
			if !out[last].join(w) {
				return nil, "two_stretches_cross"
			}
			w, out = out[last], out[:last]
		}
		out = append(out, w)
	}
	letters := lettersOf(given.block)
	for _, w := range out {
		if !letters.holdOnce(w.p.flat[w.inner.from:w.inner.to]) {
			return nil, "the_letters_stand_twice"
		}
	}
	brought := signs{}
	for _, w := range out {
		w.broughtBy(given.text, op, brought)
	}
	for _, w := range out {
		w.outside = w.around(brought, given.text, op)
	}
	for _, w := range out {
		w.count(given.text, ascii, op)
	}
	return out, ""
}

// endsIn says at which special places a window ends.
func (w *window) endsIn() []string {
	var out []string
	marked := func(at int) bool {
		return slices.ContainsFunc(w.p.runs, func(one run) bool {
			return one.at.from <= at && at < one.at.to && len(one.node.Marks) > 0
		})
	}
	from, to := placeAt(w.p.node, w.inner.from), placeAt(w.p.node, w.inner.to-1)
	if !w.starts && marked(w.p.runs[from.Run].at.from) || !w.ends && marked(w.p.runs[to.Run].at.from) {
		out = append(out, inMarkedRun)
		if slices.ContainsFunc(slices.Collect(maps.Keys(w.outside.Signs)), func(name string) bool {
			return slices.ContainsFunc(loneSigns, func(sign string) bool { return strings.Contains(name, sign) })
		}) {
			out = append(out, besideASign)
		}
	}
	if w.p.inCell && (w.starts || w.ends) {
		out = append(out, atCellsEnd)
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

func sideOf(char rune) byte {
	switch {
	case char > 0xffff:
		return 'a'
	case char >= '0' && char <= '9':
		return '0'
	case unicode.IsSpace(char):
		return ' '
	case char < utf8.RuneSelf && (unicode.IsPunct(char) || unicode.IsSymbol(char)):
		return byte(char)
	case unicode.IsPunct(char), unicode.IsSymbol(char):
		return '.'
	}
	return 'a'
}

// isSign says for each character of ASCII whether it is one.
var isSign = func() (out [utf8.RuneSelf]bool) {
	for char := range out {
		out[char] = unicode.IsPunct(rune(char)) || unicode.IsSymbol(rune(char))
	}
	return out
}()

// signs counts signs by what stands on each side of them.
type signs map[[3]byte]int

// signAt is the sign from one byte of a text to another, with what stands on each side, and with the
// given sides at the ends of the text.
func signAt(text string, from, to int, first, last byte) [3]byte {
	if from > 0 {
		before, _ := utf8.DecodeLastRuneInString(text[:from])
		first = sideOf(before)
	}
	if to < len(text) {
		after, _ := utf8.DecodeRuneInString(text[to:])
		last = sideOf(after)
	}
	return [3]byte{first, text[to-1], last}
}

// in takes the signs of a text that stand from one byte to another.
func (s signs) in(text string, within span, first, last byte) {
	for at := within.from; at < within.to; at++ {
		if char := text[at]; char < utf8.RuneSelf && isSign[char] {
			s[signAt(text, at, at+1, first, last)]++
		}
	}
}

// slashed takes the signs of a text that follow a backslash.
func (s signs) slashed(text string, first, last byte) {
	for from := 0; ; {
		at := strings.IndexByte(text[from:], '\\')
		if at < 0 || from+at+1 >= len(text) {
			return
		}
		from += at
		if next := text[from+1]; next < utf8.RuneSelf && isSign[next] {
			s[signAt(text, from, from+2, first, last)]++
		}
		from++
	}
}

// without gives the signs that are left when others are taken away, by their names.
func (s signs) without(own signs) map[string]int {
	out := make(map[string]int, len(s))
	for sign, count := range s {
		if left := count - own[sign]; left > 0 {
			out[string(sign[:])] = left
		}
	}
	return out
}

// nextTo is what stands beside a text: another node of its paragraph, or its end.
func nextTo(runs []run, index int) byte {
	if index >= 0 && index < len(runs) && runs[index].node.Type == "image" {
		return 'i'
	}
	return 'n'
}

// counts are what stands in a whole paragraph and in the line of the text that holds it.
type counts struct {
	signs, slashed, inCode signs
	elsewhere              [utf8.RuneSelf]int
	marks                  map[string]int
}

// counted counts a paragraph once, given a place in the line of the text that holds it.
func (p *paragraphAt) counted(text string, written int) *counts {
	if p.counts != nil {
		return p.counts
	}
	out := &counts{signs: signs{}, slashed: signs{}, inCode: signs{}, marks: map[string]int{}}
	p.counts = out
	p.signsIn(span{0, len(p.flat)}, out.signs)
	for _, one := range p.runs {
		for _, mark := range one.node.Marks {
			out.marks[mark.Type]++
		}
		switch {
		case one.node.Type != "text":
		case pmdoc.HasMark(one.node, "inlineCode"):
			out.inCode.slashed(one.node.Text+"`", '`', '`')
		default:
			for at := range len(one.node.Text) {
				if one.node.Text[at] != '\\' {
					continue
				}
				if at+1 == len(one.node.Text) {
					for char := range out.elsewhere {
						out.elsewhere[char]++
					}
				} else if next := one.node.Text[at+1]; next < utf8.RuneSelf {
					out.elsewhere[next]++
				}
			}
		}
	}
	for _, html := range p.held().code {
		out.inCode.slashed(html, 'n', 'n')
	}
	for _, value := range p.held().written {
		for at := range len(value) {
			if char := value[at]; char < utf8.RuneSelf {
				out.elsewhere[char]++
			}
		}
	}
	if !p.broken {
		line := span{strings.LastIndexByte(text[:written], '\n') + 1, len(text)}
		if end := strings.IndexByte(text[written:], '\n'); end >= 0 {
			line.to = written + end
		}
		out.slashed.slashed(text[line.from:line.to], ' ', ' ')
	}
	return out
}

// signsIn takes the signs that stand as text between two bytes of the paragraph's letters.
func (p *paragraphAt) signsIn(within span, out signs) {
	for index, one := range p.runs {
		if one.at.to <= within.from || one.node.Type != "text" || pmdoc.HasMark(one.node, "inlineCode") {
			continue
		}
		if one.at.from >= within.to {
			return
		}
		own := span{max(within.from-one.at.from, 0), min(within.to, one.at.to) - one.at.from}
		out.in(one.node.Text, own, nextTo(p.runs, index-1), nextTo(p.runs, index+1))
	}
}

// broughtBy takes the signs that a window brings.
func (w *window) broughtBy(text, op string, out signs) {
	for _, change := range w.changes {
		out.in(change.With, span{0, len(change.With)}, '.', '.')
	}
	if op == "upload blocks" {
		stored := text[w.written.from:w.written.to]
		out.in(stored, span{0, len(stored)}, '.', '.')
	}
}

// around gives what stands in the window's paragraph outside the window, before the window's places
// are counted in units. The signs brought are those of all windows.
func (w *window) around(brought signs, text, op string) outside {
	all := w.p.counted(text, w.written.from)
	stand, slashed, own := signs{}, signs{}, signs{}
	w.p.signsIn(w.inner, stand)
	if !w.p.broken {
		slashed.slashed(text[w.written.from:w.written.to], ' ', ' ')
	}
	w.broughtBy(text, op, own)
	marks := maps.Clone(all.marks)
	for _, one := range w.p.runs {
		if one.at.from >= w.inner.from && one.at.to <= w.inner.to {
			for _, mark := range one.node.Marks {
				if marks[mark.Type]--; marks[mark.Type] == 0 {
					delete(marks, mark.Type)
				}
			}
		}
	}
	out := outside{
		Signs:     all.signs.without(stand),
		Slashed:   all.slashed.without(slashed),
		Elsewhere: all.inCode.without(nil),
		Brought:   slices.AppendSeq([]string{}, maps.Keys(brought.without(own))),
		Marks:     slices.AppendSeq([]string{}, maps.Keys(marks)),
	}
	for sign := range all.slashed {
		if count := all.elsewhere[sign[1]]; count > 0 {
			out.Elsewhere[string(sign[1])] = count
		}
	}
	return out
}

// cut gives the window's stretch of the tree, as a paragraph, and of the text.
func (w *window) cut(text string) (*pmdoc.Node, string) {
	from, to := w.written.from, w.written.to
	if !isASCII(text) {
		from, to = bytesAt(text, from, to)
	}
	return &pmdoc.Node{Type: "paragraph", Children: cutRuns(w.p.node, placeAt(w.p.node, w.inner.from), placeAt(w.p.node, w.inner.to))}, text[from:to]
}
