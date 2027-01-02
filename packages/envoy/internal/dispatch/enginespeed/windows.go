package main

import (
	"encoding/json"
	"fmt"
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
	// whole says that the window is a whole paragraph, and size is how many bytes the paragraph's text has
	// at least.
	whole   bool
	size    int
	changes []oneChange
}

type inside struct {
	Starts bool `json:"starts"`
	Ends   bool `json:"ends"`
	Nested bool `json:"nested"`
	// Seat is where the paragraph stands: "line", "cell", "item", "open task" or "done task".
	Seat string `json:"seat"`
	// Markdown and Block are what is stored of the stretch. An edit brings the block itself.
	Markdown string          `json:"markdown"`
	Block    json.RawMessage `json:"block,omitempty"`
}

// windowsFrom is the size in bytes of a block from which its changes are handed over in windows. The
// engine writes a paragraph from that size with every backslash.
var windowsFrom = 4096

// moveBorders moves the borders that were found, for a comparison with wrong ones.
var moveBorders func(e *edges, text string, change span, upload bool) bool

// moveSeat moves the place of a whole paragraph that was found, for a comparison with wrong ones.
var moveSeat func(place span, text string) span

const (
	// tried is how many blanks are looked for in the text on each side of a change.
	tried = 128
	// lettersBeside is how many bytes on each side of a blank are looked for in the text.
	lettersBeside = 24
	// shortest is how many bytes are enough to look for.
	shortest = 5
	// longest is how many bytes a window may get longer on each side for letters that stand once.
	longest = 2048
	// besideMarks is how many bytes further out a window goes for a blank with no mark than for one in a
	// marked run, whose signs it does not see.
	besideMarks = 512
)

// paragraphAt is a paragraph of a block and its place.
type paragraphAt struct {
	node   *pmdoc.Node
	start  int
	flat   string
	runs   []run
	inCell bool
	seat   string
	where  string
	broken bool
	// plain lets a window begin and end only where no mark stands.
	plain  bool
	values *seeker
	seeker *seeker
}

// run is a text node of a paragraph: where its letters stand in the paragraph's letters.
type run struct {
	at    span
	node  *pmdoc.Node
	units int
}

const leaf = "\ufffc"

func paragraphOf(node *pmdoc.Node, start int, inCell bool) *paragraphAt {
	p := &paragraphAt{node: node, start: start, inCell: inCell, seat: "line", where: "by itself"}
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
	var ancestors []*pmdoc.Node
	var walk func(node *pmdoc.Node, at, index int)
	walk = func(node *pmdoc.Node, at, index int) {
		if node.Type == "paragraph" || node.Type == "heading" {
			inCell := len(ancestors) > 0 && strings.HasPrefix(ancestors[len(ancestors)-1].Type, "table_")
			p := paragraphOf(node, at+1, inCell)
			if len(ancestors) > 0 {
				p.seat, p.where = seatOf(ancestors, index)
			}
			out = append(out, p)
			return
		}
		at++
		ancestors = append(ancestors, node)
		defer func() { ancestors = ancestors[:len(ancestors)-1] }()
		for index, child := range node.Children {
			if child.Type == "text" {
				return
			}
			size := sizeOf(child)
			if position < 0 || position > at && position < at+size {
				walk(child, at, index)
			}
			at += size
		}
	}
	walk(block, 0, 0)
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

// wordsAt is the run that holds the byte, if a window may begin or end in it, and whether it is marked.
func (p *paragraphAt) wordsAt(at int) (words span, marked, ok bool) {
	index, found := slices.BinarySearchFunc(p.runs, at, func(r run, at int) int { return r.at.from - at })
	if !found {
		index--
	}
	if index < 0 || at >= p.runs[index].at.to || p.runs[index].node.Type != "text" || len(p.runs[index].node.Marks) > 1 ||
		slices.ContainsFunc(p.runs[index].node.Marks, func(mark pmdoc.Mark) bool { return !slices.Contains(holdsBorder, mark.Type) }) {
		return span{}, false, false
	}
	marked = len(p.runs[index].node.Marks) > 0
	return p.runs[index].at, marked, !marked || !p.plain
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
	if p.seeker == nil {
		p.seeker = seekerOf(p.flat)
	}
	_, lone := p.seeker.once(letters)
	return lone && !p.held().holds(letters)
}

// between stands between texts that are searched as one. No text of a document has it.
const between = "\x00"

// held gives what the marks and the leaves of the paragraph hold beside its letters, read once.
func (p *paragraphAt) held() *seeker {
	if p.values == nil {
		p.values = seekerOf(strings.Join(valuesOf(p.node), between))
	}
	return p.values
}

func valuesOf(node *pmdoc.Node) []string {
	var out []string
	for _, one := range node.Children {
		for _, mark := range one.Marks {
			switch mark.Type {
			case "strong", "emphasis", "strike_through", "inlineCode":
			default:
				out = slices.AppendSeq(out, mark.Strings())
			}
		}
		if html, ok := one.Attrs.Core.(pmdoc.HTMLAttrs); ok {
			out = append(out, html.Value.Value())
		} else if one.Type != "text" {
			for _, value := range attributesOf(one) {
				out = append(out, fmt.Sprint(value))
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

// fromTree looks in the text for the letters around a blank of the paragraph. It takes the next one, or
// one a little further out if that has no mark.
func (p *paragraphAt) fromTree(text *seeker, from, step int) (found border, ok bool) {
	blanks(p.flat, from, step, func(at int) (bool, bool) {
		if ok && step*(at-found.inner) > besideMarks {
			return false, false
		}
		words, marked, is := p.wordsAt(at)
		if !is || ok && marked {
			return false, true
		}
		key := lettersAt(p.flat, at, words, lettersBeside, lettersBeside)
		if key.to-key.from < shortest {
			return false, true
		}
		letters := p.flat[key.from:key.to]
		if place, lone := text.once(letters); lone && p.onlyAsText(letters) {
			found, ok = border{at, place + at - key.from}, true
			return true, marked
		}
		return true, true
	})
	return found, ok
}

// fromText looks in the paragraphs for the letters around a blank of the text. Beside a sign of
// Markdown the text has other letters than the paragraph, so it looks for fewer of them as well, and
// for those on one side. Where no window may begin or end, it goes on through the paragraph.
func (all *paragraphs) fromText(in *seeker, from, step int) (p *paragraphAt, found border) {
	text := in.text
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
				one, place := all.holderOf(in, text[letters.from:letters.to])
				if one == nil {
					continue
				}
				inner := place + at - letters.from
				words, marked, is := one.wordsAt(place)
				is = is && place+letters.to-letters.from <= words.to
				if is && !marked {
					p, found = one, border{inner, at}
				} else if next, ok := one.fromTree(in, inner, step); ok {
					p, found = one, next
				} else if is {
					p, found = one, border{inner, at}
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

// paragraphs are those of a block, with their letters as one text.
type paragraphs struct {
	each   []*paragraphAt
	starts []int
	flat   *seeker
}

func paragraphsOf(block *pmdoc.Node) *paragraphs {
	out := &paragraphs{each: paragraphsIn(block, -1)}
	flats, at := make([]string, len(out.each)), 0
	for index, one := range out.each {
		flats[index], out.starts = one.flat, append(out.starts, at)
		at += len(one.flat) + len(between)
	}
	out.flat = seekerOf(strings.Join(flats, between))
	return out
}

// holderOf gives the one paragraph with these letters, and where they stand in it, if the text has
// them once.
func (all *paragraphs) holderOf(text *seeker, letters string) (*paragraphAt, int) {
	at, lone := all.flat.once(letters)
	if !lone {
		return nil, 0
	}
	index, found := slices.BinarySearch(all.starts, at)
	if !found {
		index--
	}
	holds := all.each[index]
	if holds.held().holds(letters) {
		return nil, 0
	}
	if _, lone := text.once(letters); !lone {
		return nil, 0
	}
	return holds, at - all.starts[index]
}

// opening is where the paragraph begins in the text before a border that it holds, or before a place
// in the text alone: where its cell begins, or the word with its first letters. Without such a place
// these letters must stand in the text only once.
func (p *paragraphAt) opening(text string, next border) (border, bool) {
	if p.inCell && next.written >= 0 {
		cell := cellAround(text, lineAt(text, next.written, 1), next.written)
		return border{0, cell.to - len(strings.TrimLeft(text[cell.from:cell.to], " "))}, true
	}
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
		place, ok = place+from, place >= 0
	}
	if !ok {
		return border{}, false
	}
	return border{0, max(from, strings.LastIndexByte(text[:place], ' ')+1)}, true
}

// closing is where the paragraph ends in the text after a border. A cell and a paragraph without a line
// break are written in one line.
func (p *paragraphAt) closing(text string, last border) (border, bool) {
	if p.inCell {
		return border{len(p.flat), cellsEnd(text, last.written)}, true
	}
	if p.broken {
		return border{}, false
	}
	end := len(text)
	if at := strings.IndexByte(text[last.written:], '\n'); at >= 0 {
		end = last.written + at
	}
	return border{len(p.flat), end}, true
}

// cellAround gives the place around a byte of a line between two upright lines that no backslash
// escapes.
func cellAround(text string, line span, from int) span {
	out := line
	for at := line.from; at < line.to; at++ {
		switch {
		case text[at] == '\\':
			at++
		case text[at] != '|':
		case at < from:
			out.from = at + 1
		default:
			out.to = at
			return out
		}
	}
	return out
}

// cellsEnd is where the cell around a byte of the text ends, without the blanks after it.
func cellsEnd(text string, from int) int {
	cell := cellAround(text, lineAt(text, from, 1), from)
	return from + len(strings.TrimRight(text[from:max(cell.to, from)], " "))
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

// longer moves the borders further out by about some bytes, and says whether one of them moved. They
// do not pass the ends of the paragraph.
func (e *edges) longer(text *seeker, by int) bool {
	moved := false
	if !e.starts {
		if next, ok := e.p.fromTree(text, e.first.inner-by, -1); ok && next.written < e.first.written {
			e.first, moved = next, true
		}
	}
	if !e.ends {
		if next, ok := e.p.fromTree(text, e.last.inner+by, 1); ok && next.written > e.last.written {
			e.last, moved = next, true
		}
	}
	return moved
}

// untilOnce makes the window longer until its letters stand once in the block.
func (e *edges) untilOnce(text *seeker, own letters) bool {
	for by := lettersBeside; !own.holdOnce(e.p.flat[e.first.inner:e.last.inner]); by *= 2 {
		if by > longest || !e.longer(text, by) {
			return false
		}
	}
	return true
}

const (
	noParagraph = "no_paragraph"
	twice       = "the_letters_stand_twice"
)

// size is how many bytes the paragraph's letters have. Its text has at least as many.
func (p *paragraphAt) size() int { return len(p.flat) - len(leaf)*strings.Count(p.flat, leaf) }

// holds says whether a change of the tree stands in the paragraph.
func (p *paragraphAt) holds(change oneChange) bool {
	return change.From >= p.start && change.To <= p.start+sizeOf(p.node)-2
}

// edgesOfEdit gives the borders around a change of the tree in its paragraph, or why there are none.
func edgesOfEdit(given blockGiven, text *seeker, p *paragraphAt, change oneChange) (*edges, string) {
	e := &edges{p: p}
	from, to := e.p.byteAt(change.From-e.p.start), e.p.byteAt(change.To-e.p.start)
	var first, last bool
	e.first, first = e.p.fromTree(text, from-1, -1)
	e.last, last = e.p.fromTree(text, to, 1)
	return e, e.close(given.text, given.block.Type != "paragraph", first, last, -1)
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
func edgesOfUpload(given blockGiven, text *seeker, all *paragraphs, change oneChange, from, to int) (*edges, oneChange, string) {
	nested := given.block.Type != "paragraph"
	if strings.Contains(given.text[from:to]+change.With, "\n") && nested {
		return nil, change, "a_line_break"
	}
	before, first := all.fromText(text, from-1, -1)
	after, last := all.fromText(text, to, 1)
	if before == nil && after == nil && nested {
		return nil, change, "no_border"
	}
	if before == nil && after == nil {
		before = all.each[0]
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

// seatsFrom is the size in bytes of a list, a quotation or a table from which its changed paragraphs are
// handed over by themselves, if they are less than half of it.
var seatsFrom = smallBlock

// seatsShare says for which share of a small block its paragraphs are not handed over by themselves.
var seatsShare = 2

// windows gives the windows that hold the changes of the block, or why one of them stands in none. A
// paragraph that is long and whose text is known gives a stretch, and each other one inside a block
// gives itself.
func (f *finder) windows() ([]*window, string) {
	given, op := f.given, f.op
	nested := given.block.Type != "paragraph"
	switch {
	case given.change.uncut, !nested && len(given.text) < windowsFrom, len(given.text) < seatsFrom:
		return nil, "small"
	case !nested && !given.known:
		return nil, "the_text_is_not_known"
	}
	if f.at == nil {
		f.at = placesOf(given.text)
	}
	var out []*window
	for _, change := range given.change.Changes {
		w, why := f.windowOf(change)
		if why != "" {
			return nil, why
		}
		for last := len(out) - 1; last >= 0 && out[last].overlaps(w); last-- {
			if !out[last].join(w) {
				return nil, "two_stretches_cross"
			}
			w, out = out[last], out[:last]
		}
		out = append(out, w)
	}
	size := 0
	for _, w := range out {
		if moveBorders != nil && !w.whole && !f.letters().holdOnce(w.p.flat[w.inner.from:w.inner.to]) {
			return nil, twice
		}
		size += w.written.to - w.written.from
		if w.count(f.at, op); !w.holdsChanges(f.at, op) {
			return nil, "outside_the_borders"
		}
	}
	if nested && (len(given.text) < windowsFrom || f.ends == atParagraphs) && seatsShare*size > len(given.text) {
		return nil, "most_of_the_block"
	}
	return out, ""
}

// finder looks for the windows of one block.
type finder struct {
	given blockGiven
	op    string
	seats *seats
	at    *places
	text  *seeker
	all   *paragraphs
	own   *letters
	// edited is the paragraph of the last edit, and the next one mostly stands in it too.
	edited *paragraphAt
	ends   windowEnds
}

// windowEnds says where windows may end: at any place that fits, where no mark stands, or only at the
// ends of a paragraph inside a block.
type windowEnds int

const (
	anywhere windowEnds = iota
	inPlainWords
	atParagraphs
)

func (f *finder) letters() letters {
	if f.own == nil {
		own := lettersOf(f.given.block)
		f.own = &own
	}
	return *f.own
}

func (f *finder) windowOf(change oneChange) (*window, string) {
	if f.given.block.Type == "paragraph" {
		w, why := f.stretchOf(change)
		if w != nil {
			w.size = len(f.given.text)
		}
		return w, why
	}
	var stretch *window
	long := f.ends != atParagraphs && f.mayBeLong(change)
	if long {
		if stretch, _ = f.stretchOf(change); stretch != nil && stretch.p.size() >= windowsFrom {
			stretch.size = stretch.p.size()
			return stretch, ""
		}
	}
	if f.seats == nil {
		f.seats = seatsOf(f.given.block, f.given.text)
	}
	own, why := f.seatOf(change)
	if why != "" || own.size < windowsFrom || !f.given.known || f.ends == atParagraphs {
		return own, why
	}
	if !long {
		stretch, _ = f.stretchOf(change)
	}
	if stretch == nil || stretch.p.node != own.p.node || stretch.written.from < own.written.from || stretch.written.to > own.written.to {
		return own, ""
	}
	stretch.size = own.size
	return stretch, ""
}

// inACell are what a table writes longer than the paragraph in its cell does.
var inACell = strings.NewReplacer(`\|`, "", "<br>", "", "<br />", "")

// bytesAlone is how many bytes the text of a paragraph has at least where it stands by itself.
func bytesAlone(text string) int {
	if !strings.Contains(text, `\|`) && !strings.Contains(text, "<br") {
		return len(text)
	}
	return len(inACell.Replace(text))
}

// mayBeLong says whether the paragraph of a change inside a block may have as many bytes of letters as
// a long text. Then its text is long too, and its place in the text is not needed.
func (f *finder) mayBeLong(change oneChange) bool {
	if !f.given.known || len(f.given.text) < windowsFrom {
		return false
	}
	if f.op != "upload blocks" {
		p := f.paragraphOf(change)
		return p != nil && p.size() >= windowsFrom
	}
	text, from, to := f.given.text, f.at.byteOf(change.From), f.at.byteOf(change.To)
	line := lineAt(text, from, 1)
	if to > line.to || line.to-line.from < windowsFrom {
		return false
	}
	cell := cellAround(text, line, from)
	return to <= cell.to && cell.to-cell.from >= windowsFrom
}

// paragraphOf gives the paragraph that holds a change of the tree.
func (f *finder) paragraphOf(change oneChange) *paragraphAt {
	if f.edited != nil && f.edited.holds(change) {
		return f.edited
	}
	all := []*paragraphAt{paragraphOf(f.given.block, 1, false)}
	if f.given.block.Type != "paragraph" {
		all = paragraphsIn(f.given.block, change.From)
	}
	if len(all) != 1 || !all[0].holds(change) {
		return nil
	}
	f.edited = all[0]
	f.edited.plain = f.ends == inPlainWords
	return f.edited
}

// elsewhere says whether windows that gave no answer may end at other places, and keeps to these from
// then on. A paragraph that gets short by the change is written otherwise, so it gives itself.
func (f *finder) elsewhere(windows []*window, short bool) bool {
	switch {
	case f.ends == anywhere && !short && slices.ContainsFunc(windows, (*window).endsInMarks):
		f.ends = inPlainWords
		if f.edited != nil {
			f.edited.plain = true
		}
		if f.all != nil {
			for _, p := range f.all.each {
				p.plain = true
			}
		}
	case f.ends != atParagraphs && f.given.block.Type != "paragraph" && slices.ContainsFunc(windows, func(w *window) bool { return !w.whole }):
		f.ends = atParagraphs
	default:
		return false
	}
	return true
}

// seatOf gives the whole paragraph that holds a change.
func (f *finder) seatOf(change oneChange) (*window, string) {
	var p *paragraphAt
	var place span
	size := 0
	if f.op == "upload blocks" {
		from, to := f.at.byteOf(change.From), f.at.byteOf(change.To)
		if strings.Contains(f.given.text[from:to]+change.With, "\n") {
			return nil, "a_line_break"
		}
		var ok bool
		if p, place, ok = f.seats.holding(from, to); !ok {
			return nil, noParagraph
		}
		size = bytesAlone(f.given.text[place.from:place.to])
		if moveSeat != nil {
			if place = moveSeat(place, f.given.text); from < place.from || from > place.to {
				return nil, "no_wrong_border"
			}
		}
		if to > place.to {
			if change, ok = change.movedLeft(f.given.text, from, to, to-place.to); !ok {
				return nil, "outside_the_borders"
			}
		}
	} else {
		index := slices.IndexFunc(f.seats.each, func(p *paragraphAt) bool { return p.holds(change) })
		if index < 0 {
			return nil, noParagraph
		}
		var ok bool
		if place, ok = f.seats.place(index); !ok {
			return nil, "no_place"
		}
		p, size = f.seats.each[index], bytesAlone(f.given.text[place.from:place.to])
		if moveSeat != nil {
			place = moveSeat(place, f.given.text)
		}
	}
	if !betweenBlanks(f.given.text, place) {
		return nil, "no_place"
	}
	return &window{p: p, inner: span{0, len(p.flat)}, written: place, starts: true, ends: true, nested: true, whole: true, size: size, changes: []oneChange{change}}, ""
}

// betweenBlanks says whether a place in a text begins and ends at a blank or at the end of a line. The
// engine does not see a backslash before it.
func betweenBlanks(text string, at span) bool {
	return (at.from == 0 || text[at.from-1] == ' ' || text[at.from-1] == '\n') &&
		(at.to == len(text) || text[at.to] == ' ' || text[at.to] == '\n')
}

// stretchOf gives the stretch of a long paragraph that holds a change.
func (f *finder) stretchOf(change oneChange) (*window, string) {
	given, op := f.given, f.op
	if f.text == nil {
		f.text = seekerOf(given.text)
	}
	var e *edges
	var why string
	if op == "upload blocks" {
		if f.all == nil {
			f.all = paragraphsOf(given.block)
		}
		if len(f.all.each) == 0 {
			return nil, noParagraph
		}
		from := f.at.byteOf(change.From)
		e, change, why = edgesOfUpload(given, f.text, f.all, change, from, f.at.byteOf(change.To))
	} else if p := f.paragraphOf(change); p == nil {
		return nil, noParagraph
	} else {
		e, why = edgesOfEdit(given, f.text, p, change)
	}
	if why == "" && !e.untilOnce(f.text, f.letters()) {
		why = twice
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
	return &window{p: e.p, inner: span{first.inner, last.inner}, written: span{first.written, last.written}, starts: e.starts, ends: e.ends, nested: given.block.Type != "paragraph", changes: []oneChange{change}}, ""
}

// overlaps says whether a later window begins before this one ends, or is of the same whole paragraph.
func (w *window) overlaps(next *window) bool {
	return w.written.to > next.written.from || w.whole && next.whole && w.p.node == next.p.node
}

// endsInMarks says whether a window begins or ends in a marked run.
func (w *window) endsInMarks() bool {
	marked := func(unit int) bool { return len(w.p.runs[placeAt(w.p.node, unit).Run].node.Marks) > 0 }
	return !w.whole && (!w.starts && marked(w.inner.from) || !w.ends && marked(w.inner.to-1))
}

// endsIn says at which special places a window ends.
func (w *window) endsIn() []string {
	if w.whole {
		return []string{"of a whole paragraph " + w.p.where}
	}
	var out []string
	if w.endsInMarks() {
		out = append(out, inMarkedRun)
		from, to := w.p.byteAt(w.inner.from), w.p.byteAt(w.inner.to)
		if outside := w.p.flat[:from] + w.p.flat[to:]; slices.ContainsFunc(loneSigns, func(sign string) bool { return strings.Contains(outside, sign) }) {
			out = append(out, besideASign)
		}
	}
	if w.p.inCell && (w.starts || w.ends) {
		out = append(out, atCellsEnd)
	}
	return out
}

// join takes a later window that begins before this one ends. A change that was moved left to end in its
// window can begin before the change before it ends, and then both make one place that neither holds.
func (w *window) join(next *window) bool {
	if next.changes[0].From < w.changes[len(w.changes)-1].To {
		return false
	}
	if w.p.node != next.p.node || next.inner.to < w.inner.to || next.written.to < w.written.to ||
		next.written.from < w.written.from && next.inner.from > w.inner.from {
		return false
	}
	if next.written.from < w.written.from {
		w.inner.from, w.written.from, w.starts = next.inner.from, next.written.from, next.starts
	}
	w.inner.to, w.written.to, w.ends = next.inner.to, next.written.to, next.ends
	w.changes = append(w.changes, next.changes...)
	return true
}

// count turns the window's places in its paragraph into units, and those of its changes into places in
// the window.
func (w *window) count(at *places, op string) {
	w.inner = span{w.p.unitsAt(w.inner.from), w.p.unitsAt(w.inner.to)}
	by := w.p.start + w.inner.from - 1
	if op == "upload blocks" {
		by = at.unitAt(w.written.from)
	}
	w.changes = slices.Clone(w.changes)
	for index := range w.changes {
		w.changes[index].From -= by
		w.changes[index].To -= by
	}
}

// holdsChanges says whether the counted changes stand between the borders.
func (w *window) holdsChanges(at *places, op string) bool {
	within := span{1, w.inner.to - w.inner.from + 1}
	if op == "upload blocks" {
		from := at.unitAt(w.written.from)
		within = span{0, at.unitAt(w.written.to) - from}
	}
	return !slices.ContainsFunc(w.changes, func(change oneChange) bool {
		return change.From < within.from || change.To > within.to
	})
}

// isSign says for each character of ASCII whether it is one.
var isSign = func() (out [utf8.RuneSelf]bool) {
	for char := range out {
		out[char] = unicode.IsPunct(rune(char)) || unicode.IsSymbol(rune(char))
	}
	return out
}()

// cut gives the window's stretch of the tree, as a paragraph, and of the text.
func (w *window) cut(text string) (*pmdoc.Node, string) {
	return &pmdoc.Node{Type: "paragraph", Children: cutRuns(w.p.node, placeAt(w.p.node, w.inner.from), placeAt(w.p.node, w.inner.to))}, text[w.written.from:w.written.to]
}
