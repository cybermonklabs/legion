package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type changedBlock struct {
	Block     json.RawMessage `json:"block"`
	Changes   []oneChange     `json:"changes"`
	Footnotes []string        `json:"footnotes,omitempty"`
	Inside    *inside         `json:"inside,omitempty"`

	// uncut asks for the whole block, and piecesOnly for nothing if no windows hold the changes.
	uncut      bool
	piecesOnly bool
}

// ask adds a change of a block to the request: as the tree and the new words, or as the new text.
func (r *request) ask(op string, block *pmdoc.Node, text string, change changedBlock) {
	if op == "upload blocks" {
		r.Op = "upload"
		r.Parts = append(r.Parts, part{Markdown: changedText(text, change.Changes), Footnotes: change.Footnotes, Inside: change.Inside})
		return
	}
	r.Op, change.Block = op, blockJSON(block)
	r.Blocks = append(r.Blocks, change)
}

// ends is where the first of the changes starts and the last one ends.
func (b changedBlock) ends() (first, last int) {
	return b.Changes[0].From, b.Changes[len(b.Changes)-1].To
}

func (b changedBlock) moved(by int) changedBlock {
	b.Changes = slices.Clone(b.Changes)
	for index := range b.Changes {
		b.Changes[index].From += by
		b.Changes[index].To += by
	}
	return b
}

var (
	errReadsOtherwise = errors.New("the engine's text reads back otherwise")
	errSeveralBlocks  = errors.New("the engine answers several blocks for one")
)

func blockJSON(block *pmdoc.Node) json.RawMessage {
	out, err := pmdoc.ValidDocument{}.BlockJSON(block)
	check(err)
	return out
}

// bytesAt turns two places counted in UTF-16 units into places in bytes.
func bytesAt(text string, from, to int) (int, int) {
	first := byteOf(text, from)
	return first, first + byteOf(text[first:], to-from)
}

// byteOf is the byte of a text at which a UTF-16 unit begins.
func byteOf(text string, unit int) int {
	for at := range len(text) {
		if char := text[at]; char < utf8.RuneSelf || char >= 0xC0 {
			if unit <= 0 {
				return at
			}
			unit--
			if char >= 0xF0 {
				unit--
			}
		}
	}
	return len(text)
}

func isASCII(text string) bool {
	for at := range len(text) {
		if text[at] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// textChange is where two texts of one block differ, at whole characters.
func textChange(old, next string) (from, to, end int) {
	from = commonPrefix(old, next)
	for from > 0 && from < len(old) && !utf8.RuneStart(old[from]) || from > 0 && from < len(next) && !utf8.RuneStart(next[from]) {
		from--
	}
	tail := 0
	for tail < len(old)-from && tail < len(next)-from && old[len(old)-1-tail] == next[len(next)-1-tail] {
		tail++
	}
	for tail > 0 && !utf8.RuneStart(old[len(old)-tail]) {
		tail--
	}
	return from, len(old) - tail, len(next) - tail
}

// withInline is block with the inline nodes of one textblock replaced. start is the place of the
// textblock's content, counted as ProseMirror does, with the block at 0.
func withInline(block *pmdoc.Node, start int, nodes []*pmdoc.Node) *pmdoc.Node {
	out := *block
	if start == 1 {
		out.Children = nodes
		return &out
	}
	position := 1
	for index, child := range block.Children {
		size := sizeOf(child)
		if start > position && start < position+size {
			out.Children = slices.Clone(block.Children)
			out.Children[index] = withInline(child, start-position, nodes)
			return &out
		}
		position += size
	}
	panic("no textblock there")
}

func placeAt(block *pmdoc.Node, unit int) place {
	for run, child := range block.Children {
		size := sizeOf(child)
		if unit < size {
			return place{Run: run, Byte: byteOf(child.Text, unit)}
		}
		unit -= size
	}
	return place{Run: len(block.Children)}
}

type writtenBlock struct {
	block *pmdoc.Node
	text  string
	cut   bool

	pieces int
}

type blockGiven struct {
	block  *pmdoc.Node
	text   string
	change changedBlock
	// known says that the engine writes the text with the same bytes.
	known bool
}

// changeBlock has the engine change one block, and puts the answer in its place.
func changeBlock(engine *mdengine.Engine, op string, block *pmdoc.Node, text string, change changedBlock, c *clock) (writtenBlock, error) {
	if out, ok := changeInside(engine, op, blockGiven{block: block, text: text, change: change}, change.Footnotes, c); ok {
		return out, nil
	}
	out, err := changeBlocks(engine, op, 1, []blockGiven{{block: block, text: text, change: change}}, c)
	if err != nil {
		return writtenBlock{}, err
	}
	return out[0], nil
}

// changeBlocks has the engine change blocks, shared by their size among as many calls as shares
// says, and puts each answer in its place.
func changeBlocks(engine *mdengine.Engine, op string, shares int, given []blockGiven, c *clock) ([]writtenBlock, error) {
	out := make([]writtenBlock, len(given))
	if shares == 1 {
		all := make([]int, len(given))
		for index := range all {
			all[index] = index
		}
		return out, callBlocks(engine, op, given, all, out, c)
	}
	places, sizes := make([][]int, shares), make([]int, shares)
	order := make([]int, len(given))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(a, b int) int { return len(given[b].text) - len(given[a].text) })
	for _, index := range order {
		least := slices.Index(sizes, slices.Min(sizes))
		sizes[least] += len(given[index].text)
		places[least] = append(places[least], index)
	}
	failures := make([]error, shares)
	c.part("calls at one time", func() {
		var calls sync.WaitGroup
		for share, own := range places {
			if len(own) > 0 {
				calls.Go(func() { failures[share] = callBlocks(engine, op, given, own, out, newClock()) })
			}
		}
		calls.Wait()
	})
	return out, errors.Join(failures...)
}

func callBlocks(engine *mdengine.Engine, op string, given []blockGiven, own []int, out []writtenBlock, c *clock) error {
	type share struct {
		table      *tableParts
		first, end int
	}
	shares := make([]share, len(own))
	var asked []blockGiven
	tables := 0
	for _, index := range own {
		if one := &given[index]; !one.change.uncut && len(one.text) >= windowsFrom {
			learn(engine, one.text)
			c.part("look the text up", func() { one.known, _ = isKnown(one.text) })
		}
	}
	c.part("cut the cells", func() {
		for at, index := range own {
			shares[at].first = len(asked)
			if table, ok := tableOf(given[index], op); ok {
				shares[at].table, tables = table, tables+1
				asked = append(asked, table.given...)
			} else {
				asked = append(asked, given[index])
			}
			shares[at].end = len(asked)
		}
	})
	written, failures, err := askBlocks(engine, op, asked, c)
	if err != nil && tables == 0 {
		return err
	}
	var again []int
	for at, index := range own {
		one := shares[at]
		if one.table != nil {
			if err == nil && !slices.ContainsFunc(failures[one.first:one.end], func(failure error) bool { return failure != nil }) {
				var whole writtenBlock
				ok := false
				c.part("place", func() { whole, ok = one.table.into(written[one.first:one.end]) })
				if ok {
					out[index] = whole
					continue
				}
			}
			again = append(again, index)
			continue
		}
		if err != nil {
			again = append(again, index)
			continue
		}
		if failures[one.first] != nil {
			return failures[one.first]
		}
		out[index] = written[one.first]
	}
	if len(again) == 0 {
		return nil
	}
	c.count("asked again")
	all := make([]blockGiven, len(again))
	for at, index := range again {
		all[at] = given[index]
	}
	written, failures, err = askBlocks(engine, op, all, c)
	if err != nil {
		return err
	}
	for at, index := range again {
		if failures[at] != nil {
			return failures[at]
		}
		out[index] = written[at]
	}
	return nil
}

// noStretch begins the note that says why no stretch was taken.
const noStretch = "no stretch: "

// tookStretch begins the note that says where a stretch that was taken ends.
const tookStretch = "a stretch "

// askBlocks asks for the changes of blocks in windows, and for the blocks whose windows do not give
// them in other windows or as a whole.
func askBlocks(engine *mdengine.Engine, op string, given []blockGiven, c *clock) ([]writtenBlock, []error, error) {
	out, failures := make([]writtenBlock, len(given)), make([]error, len(given))
	finders := make([]*finder, len(given))
	left := make([]int, len(given))
	for index, one := range given {
		left[index], finders[index] = index, &finder{given: one, op: op}
	}
	var again []int
	for len(left) > 0 {
		whole, elsewhere, err := askWindows(engine, op, finders, left, out, c)
		if err != nil {
			return nil, nil, err
		}
		if len(elsewhere) > 0 {
			c.count("asked again")
		}
		again, left = append(again, whole...), elsewhere
	}
	again = slices.DeleteFunc(again, func(index int) bool { return given[index].change.piecesOnly })
	if len(again) == 0 {
		return out, failures, nil
	}
	slices.Sort(again)
	r := request{}
	c.part("hand over", func() {
		for _, index := range again {
			r.ask(op, given[index].block, given[index].text, given[index].change)
		}
	})
	got, err := askChanged(engine, r, c)
	if err != nil {
		return nil, nil, err
	}
	c.part("place", func() {
		for at, index := range again {
			out[index], failures[index] = placed(got[at])
			if isList(given[index].block) {
				out[index].text = withMarkerOf(given[index].text, out[index].text)
			}
		}
	})
	return out, failures, nil
}

// itemsMarker is the marker of an item that stands at the beginning of a line.
var itemsMarker = regexp.MustCompile(`(?m)^(\d*)([-*.)])( |$)`)

// withMarkerOf gives the items of a written list the sign that the stored list has. The engine writes a
// list by itself with its first sign, and a list right after another one with its second.
func withMarkerOf(stored, written string) string {
	for _, signs := range [][2]string{{"-", "*"}, {".", ")"}} {
		old, now := itemsMarker.FindStringSubmatchIndex(stored), itemsMarker.FindStringSubmatchIndex(written)
		if old == nil || now == nil || old[0] != 0 || now[0] != 0 || stored[old[4]:old[5]] != signs[1] || written[now[4]:now[5]] != signs[0] {
			continue
		}
		return itemsMarker.ReplaceAllStringFunc(written, func(item string) string {
			return strings.Replace(item, signs[0], signs[1], 1)
		})
	}
	return written
}

// askWindows asks for the changes of some blocks in windows. It gives the blocks that are to be asked
// for as a whole, and those whose windows may end elsewhere.
func askWindows(engine *mdengine.Engine, op string, finders []*finder, left []int, out []writtenBlock, c *clock) (whole, elsewhere []int, err error) {
	type share struct {
		windows []*window
		first   int
	}
	shares := make([]share, len(left))
	r, asked := request{}, 0
	c.part("find the windows", func() {
		for index, number := range left {
			one := finders[number].given
			windows, why := finders[number].windows()
			if why != "" {
				c.count(noStretch + why)
			}
			shares[index] = share{windows, asked}
			for _, w := range shares[index].windows {
				paragraph, text := w.cut(one.text)
				own := &inside{Starts: w.starts, Ends: w.ends, Nested: w.nested, Seat: w.p.seat, Markdown: text}
				if op == "upload blocks" {
					own.Block = blockJSON(paragraph)
				}
				r.ask(op, paragraph, text, changedBlock{Changes: w.changes, Footnotes: one.change.Footnotes, Inside: own})
			}
			asked += len(shares[index].windows)
		}
	})
	var got []writtenPart
	if asked > 0 {
		if got, err = askChanged(engine, r, c); err != nil {
			return nil, nil, err
		}
	}
	c.part("place", func() {
		for index, number := range left {
			own, one := shares[index], finders[number].given
			answered := got[min(own.first, len(got)):min(own.first+len(own.windows), len(got))]
			if len(own.windows) > 0 && !slices.ContainsFunc(answered, func(part writtenPart) bool { return !part.Same }) && !getsShort(own.windows, answered) {
				out[number] = one.withWindows(own.windows, answered)
				for _, w := range own.windows {
					c.piece(w, one.text)
					for _, where := range w.endsIn() {
						c.count(tookStretch + where)
					}
				}
				continue
			}
			refused := slices.ContainsFunc(answered, func(part writtenPart) bool { return !part.Same })
			if finders[number].elsewhere(own.windows, !refused) {
				elsewhere = append(elsewhere, number)
				continue
			}
			for index, part := range answered {
				if !part.Same && own.windows[index].whole {
					c.count(noStretch + "a_whole_paragraph_refused_for_" + part.Why)
				} else if !part.Same {
					c.count(noStretch + "refused_for_" + part.Why)
				}
			}
			whole = append(whole, number)
		}
	})
	return whole, elsewhere, nil
}

// getsShort says whether a paragraph that gave a stretch is not long any more. Then the engine writes it
// otherwise.
func getsShort(windows []*window, answered []writtenPart) bool {
	sizes := map[*pmdoc.Node]int{}
	for index, w := range windows {
		if w.whole {
			continue
		}
		if _, is := sizes[w.p.node]; !is {
			sizes[w.p.node] = w.size
		}
		sizes[w.p.node] += bytesAlone(answered[index].Markdown) - (w.written.to - w.written.from)
	}
	for _, size := range sizes {
		if size < windowsFrom {
			return true
		}
	}
	return false
}

func askChanged(engine *mdengine.Engine, r request, c *clock) ([]writtenPart, error) {
	var encoded []byte
	c.part("request", func() { encoded = encodeRequest(r) })
	c.request(len(encoded))
	var answered string
	c.count("calls")
	c.part("engine", func() {
		var err error
		answered, err = engine.Call(c.ctx(), encoded)
		check(err)
	})
	var got answer
	var err error
	c.part("decode", func() { got, err = decodeAnswer(answered) })
	if err != nil {
		return nil, err
	}
	c.steps(got.Steps)
	return got.Parts, nil
}

func placed(written writtenPart) (writtenBlock, error) {
	if !written.Same {
		return writtenBlock{}, errReadsOtherwise
	}
	blocks := blocksOf(written.Content)
	if len(blocks) != 1 {
		return writtenBlock{}, errSeveralBlocks
	}
	return writtenBlock{block: blocks[0], text: written.Markdown}, nil
}

// withWindows puts what the engine answers for each window in its place.
func (g blockGiven) withWindows(windows []*window, written []writtenPart) writtenBlock {
	out := writtenBlock{cut: true, pieces: len(windows), block: g.block}
	var text strings.Builder
	text.Grow(len(g.text) + len(g.text)/8)
	at := 0
	for index, w := range windows {
		text.WriteString(g.text[at:w.written.from])
		text.WriteString(written[index].Markdown)
		at = w.written.to
	}
	text.WriteString(g.text[at:])
	out.text = text.String()
	for end := len(windows); end > 0; {
		in, first := windows[end-1].p, end-1
		for first > 0 && windows[first-1].p.node == in.node {
			first--
		}
		out.block = withInline(out.block, in.start, in.replaced(windows[first:end], written[first:end]))
		end = first
	}
	return out
}

// replaced is the paragraph with what the engine answers for each of its windows in its place.
func (p *paragraphAt) replaced(windows []*window, written []writtenPart) []*pmdoc.Node {
	parts, from := make([][]*pmdoc.Node, 0, 2*len(windows)+1), place{}
	for index, w := range windows {
		parts = append(parts, cutRuns(p.node, from, placeAt(p.node, w.inner.from)), blocksOf(written[index].Content)[0].Children)
		from = placeAt(p.node, w.inner.to)
	}
	return joined(append(parts, cutRuns(p.node, from, place{Run: len(p.node.Children)}))...)
}

func toUnits(text string, at int) int {
	if isASCII(text) {
		return at
	}
	return units(text[:at])
}

func (w *writer) richBlock() string {
	paragraph := func() string { return w.richParagraph(w.random.IntN(2) == 0) }
	nest := func(text, first, rest string) string { return first + strings.ReplaceAll(text, "\n", "\n"+rest) }
	one := func() string { return strings.ReplaceAll(strings.ReplaceAll(paragraph(), "\\\n", " "), "\n", " ") }
	switch w.random.IntN(14) {
	case 12, 13:
		return w.typedBlock(func(paragraphs bool) string {
			if paragraphs {
				return w.richParagraph(true)
			}
			return w.richBlock()
		})
	case 0:
		return strings.Repeat("#", 1+w.random.IntN(4)) + " " + one()
	case 1:
		return nest(paragraph(), "- ", "  ") + "\n" + nest(paragraph(), "- ", "  ") + "\n" + nest(one(), "  - ", "    ")
	case 2:
		return nest(paragraph(), "1. ", "   ") + "\n\n   " + nest(paragraph(), "", "   ") + "\n\n" + nest(paragraph(), "2. ", "   ")
	case 3:
		rows := []string{"| " + w.word() + " | " + w.word() + " |", "| --- | --- |"}
		for range 2 + w.random.IntN(4) {
			rows = append(rows, "| "+strings.ReplaceAll(one(), "|", "")+" | "+strings.ReplaceAll(one(), "|", "")+" |")
		}
		return strings.Join(rows, "\n")
	case 4:
		return nest(paragraph()+"\n\n"+paragraph(), "> ", "> ")
	case 5:
		return ":::callout{#c1 kind=\"note\"}\n" + paragraph() + "\n\n- " + nest(paragraph(), "", "  ") + "\n:::"
	default:
		return paragraph()
	}
}

// typedBlock is a typed block of several blocks, in some of which only paragraphs may stand.
func (w *writer) typedBlock(inner func(paragraphs bool) string) string {
	kind := w.random.IntN(len(typedKinds))
	var blocks []string
	for range 2 + w.random.IntN(5) {
		if next := inner(typedKinds[kind].paragraphs); !strings.HasPrefix(next, ":::") {
			blocks = append(blocks, next)
		}
	}
	if len(blocks) == 0 {
		blocks = []string{w.words(4)}
	}
	return fmt.Sprintf(typedKinds[kind].head, w.random.IntN(1_000_000)) + "\n" + strings.Join(blocks, "\n\n") + "\n:::"
}

var typedKinds = []struct {
	head       string
	paragraphs bool
}{
	{`:::callout{#c%d kind="note"}`, false},
	{`:::decision{#c%d}`, false},
	{`:::requirement{#c%d}`, true},
}

func (w *writer) newText() string {
	switch w.random.IntN(21) {
	case 17, 18, 19, 20:
		return closingAlone[w.random.IntN(len(closingAlone))]
	case 0, 1, 2:
		return w.word()
	case 3, 4:
		return w.words(2 + w.random.IntN(6))
	case 5:
		return w.word() + " `" + w.word() + "` **" + w.words(2) + "**"
	case 6:
		return "`" + w.word()
	case 7:
		return "*" + w.word()
	case 8:
		return "[" + w.word()
	case 9:
		return []string{"#", "-", ">", "1.", "+", "="}[w.random.IntN(6)] + " " + w.word()
	case 10:
		return ""
	case 11:
		return "[" + w.words(2) + "](https://example.com/" + w.word() + ") and ~~" + w.word() + "~~"
	case 12:
		return w.word() + "\n" + w.word()
	case 13:
		return w.word() + "[^note] " + w.word()
	case 14:
		return "[^note]"
	case 15:
		return w.word() + "[^none]"
	default:
		return oddWords[w.random.IntN(len(oddWords))]
	}
}

// openAlone and closingAlone are signs that are nothing by themselves, for a stored text and for a
// change of it.
var (
	openAlone    = []string{"[gate", "<b gate", "<gate", "~gate", "~5", "~~gate", "*gate", "**gate", "_gate", "`gate", "gate*", "gate~", "gate~~", "gate]", "gate](u)", "![gate", ":x[gate", "a*b", "\"<", `\\~5`, `\\[gate`, `\\*gate`, `\\<gate`, `\\\~5`, `\\\[gate`, `\\\*gate`, `\\\<gate`, "`a\\*`", "`\\<gate`"}
	closingAlone = []string{"road](https://example.com/u)", " road>", "road~", "road~~", "road*", "road**", "road_", "road`", "\">", " -> ", "a*b", "a**b**", "a~~b~~", " `road` ", " ~5 ", " gone~ ", " *road", " ~road", " ~~road", " [road", " <road", "a~b"}
)

// openAndClose are texts of which one opens what the other closes, each of them nothing by itself.
var openAndClose = [][2]string{
	{" **gate ", " road** "}, {" *gate ", " road* "}, {" _gate ", " road_ "}, {" `gate ", " road` "}, {" ``gate ", " road`` "},
	{" ~~gate ", " road~~ "}, {" [gate ", " road](https://example.com) "}, {" ![gate ", " road](https://example.com) "},
	{" <gate ", " road> "}, {" <!-- gate ", " road --> "}, {" <b>gate ", " road</b> "}, {" $gate ", " road$ "},
}

// changesIn gives one change or a few, at any place within.
func (w *writer) changesIn(within span) []oneChange {
	count := []int{1, 1, 2, 2, 3}[w.random.IntN(5)]
	places := make([]int, count)
	for index := range places {
		places[index] = within.from + w.random.IntN(within.to-within.from+1)
	}
	slices.Sort(places)
	out := make([]oneChange, count)
	for index, from := range places {
		end := within.to
		if index+1 < count {
			end = places[index+1]
		}
		out[index] = oneChange{from, min(from+w.random.IntN(24), end), w.newText()}
	}
	switch plain := w.random.IntN(4); {
	case plain < 2:
		for index := range out {
			out[index] = oneChange{out[index].From, out[index].From, []string{" " + w.word() + " ", w.word(), " **" + w.words(2) + "** "}[w.random.IntN(3)]}
		}
	case plain == 2 && count > 1:
		pair := openAndClose[w.random.IntN(len(openAndClose))]
		out[0].With, out[count-1].With = pair[0], pair[1]
	}
	return out
}

// besideBorders are words that a border of a stretch may stand beside.
var besideBorders = []string{"1.", "2)", "www.", "www.gate", "http://", "|", "<", ">", "&", "&amp;", "&#35;", `\`, `\\`, `gate\`, "#", "+", "=", ":", "é", "—", "日本語", "🙂", "é—🙂日", "gate🙂", "🙂gate"}

// endIn is a place in the text of a block where a cell or a line begins or ends, or is less than 0.
func (w *writer) endIn(text string) int {
	var places []int
	for at := range text {
		rest := text[at:]
		if strings.HasPrefix(rest, " |") || strings.HasPrefix(rest, "| ") || rest[0] == '\n' {
			places = append(places, at, min(at+1, len(text)))
		}
	}
	if len(places) == 0 {
		return -1
	}
	return places[w.random.IntN(len(places))]
}

// overlap says whether a change begins before the one before it ends.
func overlap(changes []oneChange) bool {
	for index := 1; index < len(changes); index++ {
		if changes[index].From < changes[index-1].To {
			return true
		}
	}
	return false
}

// atCharacters moves the ends of changes of a block's tree that stand inside a character of two units
// to its beginning.
func atCharacters(block *pmdoc.Node, changes []oneChange) {
	var walk func(node *pmdoc.Node, at int)
	walk = func(node *pmdoc.Node, at int) {
		for _, child := range node.Children {
			size := sizeOf(child)
			if child.Type != "text" {
				walk(child, at+1)
			}
			inside := func(unit int) int {
				if child.Type == "text" && unit > at && unit < at+size && units(child.Text[:byteOf(child.Text, unit-at)]) != unit-at {
					return unit - 1
				}
				return unit
			}
			for index, one := range changes {
				changes[index] = oneChange{inside(one.From), inside(one.To), one.With}
			}
			at += size
		}
	}
	walk(block, 1)
}

// withLoneSigns puts a few lone signs between the words of a text.
func (w *writer) withLoneSigns(text string) string {
	for range w.random.IntN(12) {
		at := w.random.IntN(len(text))
		if blank := strings.IndexByte(text[at:], ' '); blank > 0 && !strings.Contains(text[max(at+blank-3, 0):at+blank], "\n") {
			at += blank
			text = text[:at] + " " + besideBorders[w.random.IntN(len(besideBorders))] + text[at:]
		}
	}
	for range 1 + w.random.IntN(2) {
		at := w.random.IntN(len(text))
		if blank := strings.IndexByte(text[at:], ' '); blank > 0 && !strings.Contains(text[max(at+blank-3, 0):at+blank], "\n") {
			at += blank
			text = text[:at] + " " + openAlone[w.random.IntN(len(openAlone))] + text[at:]
		}
	}
	return text
}

// misplace moves a border of a window by a few letters, on both sides alike or not.
func (w *writer) misplace(at border, flat, text string) border {
	by := w.random.IntN(41) - 20
	moved := border{at.inner + by, at.written + by}
	if w.random.IntN(3) == 0 {
		moved.written += w.random.IntN(21) - 10
	}
	moved.inner, moved.written = min(max(moved.inner, 0), len(flat)-1), min(max(moved.written, 0), len(text)-1)
	if w.random.IntN(3) > 0 {
		if blank := strings.IndexByte(flat[moved.inner:], ' '); blank >= 0 {
			moved.inner += blank
		}
		if blank := strings.IndexByte(text[moved.written:], ' '); blank >= 0 {
			moved.written += blank
		}
	}
	for moved.inner > 0 && !utf8.RuneStart(flat[moved.inner]) {
		moved.inner--
	}
	for moved.written > 0 && !utf8.RuneStart(text[moved.written]) {
		moved.written--
	}
	return moved
}

// misplacedSeat moves one end of a paragraph's place by a few bytes, or both, but never to other bytes with
// the same words: only the search can tell two such places apart, since it counts them.
func (w *writer) misplacedSeat(at span, text string) span {
	right := trimmed(at, text)
	by := func() int { return w.random.IntN(13) - 6 }
	switch w.random.IntN(3) {
	case 0:
		at.from += by()
	case 1:
		at.to += by()
	default:
		at.from, at.to = at.from+by(), at.to+by()
	}
	at.from = min(max(at.from, 0), len(text))
	at.to = min(max(at.to, at.from), len(text))
	for at.from > 0 && at.from < len(text) && !utf8.RuneStart(text[at.from]) {
		at.from--
	}
	for at.to < len(text) && !utf8.RuneStart(text[at.to]) {
		at.to++
	}
	if moved := trimmed(at, text); moved != right && text[moved.from:moved.to] == text[right.from:right.to] {
		return right
	}
	return at
}

func trimmed(at span, text string) span {
	words := text[at.from:at.to]
	from := at.from + len(words) - len(strings.TrimLeft(words, " "))
	return span{from, from + len(strings.Trim(words, " "))}
}

// misplaced moves the borders of the edges, and says whether the change of the tree or of the text
// still stands between them.
func (w *writer) misplaced(e *edges, text string, change span, upload bool) bool {
	if !e.starts {
		e.first = w.misplace(e.first, e.p.flat, text)
	}
	if !e.ends {
		e.last = w.misplace(e.last, e.p.flat, text)
	}
	if e.first.inner > e.last.inner || e.first.written > e.last.written {
		return false
	}
	if upload {
		return e.first.written < change.from && change.to <= e.last.written
	}
	return e.first.inner < change.from && change.to <= e.last.inner
}

// sameChange holds a change that is made from a piece against the same one of the whole block. In a
// text as it was typed a piece leaves the rest as it stands and the whole block spells it anew, so
// both texts are read and written once more before they are compared.
func sameChange(engine *mdengine.Engine, cut, whole writtenBlock, typed bool, notes []string) (texts, blocks bool) {
	blocks = cut.block.Equal(whole.block)
	if cut.text == whole.text || !typed {
		return cut.text == whole.text, blocks
	}
	var again [2]writtenBlock
	for index, text := range []string{cut.text, whole.text} {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: notes}}})
		if err != nil {
			return false, blocks
		}
		if again[index], err = placed(got.Parts[0]); err != nil {
			return false, blocks
		}
	}
	return again[0].text == again[1].text && again[0].block.Equal(again[1].block), blocks
}

// compareBlocks changes generated blocks at any place, inside marks too, and holds what the engine
// answers from a piece against what it answers from the whole block. One of six blocks is stored in
// the Go copy's spelling. If moved, the borders of the windows are put where they do not
// belong. With only a kind of place, it takes that kind's blocks and changes, and prints no sums.
func compareBlocks(engine *mdengine.Engine, count int, seed uint64, show int, moved bool, only *kind) map[string]int {
	holdersFrom, seatsFrom, seatsShare = 1, 1, 0
	w := &writer{random: rand.New(rand.NewPCG(seed, 11))}
	moveBorders, moveSeat = nil, nil
	if moved {
		moveBorders, moveSeat = w.misplaced, w.misplacedSeat
	}
	canonical := func(text string, footnotes []string) (writtenBlock, error) {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: footnotes}}})
		if err != nil {
			return writtenBlock{}, err
		}
		return placed(got.Parts[0])
	}
	type tally struct{ changes, cut, several, differ, refused int }
	tallies := map[string]*tally{}
	notes := []string{"note"}
	type refusal struct{ refused, goTakes int }
	refusals := map[string]*refusal{}
	all := newClock()
	for range count {
		made := ""
		if only != nil {
			made = only.make(w)
		} else if made = w.richBlock(); w.random.IntN(3) > 0 {
			made = w.withLoneSigns(made)
		}
		first, err := canonical(made, notes)
		if err != nil {
			continue
		}
		text, block, goSpelled := first.text, first.block, w.random.IntN(6) == 0
		if only != nil && only.asMade {
			text, goSpelled = strings.TrimRight(made, "\n"), true
		} else if only != nil {
			goSpelled = false
		} else if goSpelled {
			spelled := goReader{}.read(text+"\n\n[^note]: z", newClock())
			if spelled.err != nil || len(spelled.texts) != 2 {
				continue
			}
			text = spelled.texts[0]
			again, err := canonical(text, notes)
			if err != nil || !again.block.Equal(block) {
				continue
			}
		}
		for _, op := range []string{"edit blocks", "upload blocks"} {
			for range 6 {
				within := span{0, len(text)}
				if op == "edit blocks" {
					start, size := w.textblockIn(block)
					if size == 0 {
						continue
					}
					within = span{start, start + size}
				}
				change := changedBlock{Changes: w.changesIn(within), Footnotes: notes}
				if only != nil && only.places != nil {
					if change.Changes = only.places(w, op, block, text); change.Changes == nil {
						continue
					}
				} else if w.random.IntN(4) == 0 {
					if op == "edit blocks" {
						change.Changes = []oneChange{{within.to, within.to, " " + w.newText()}}
					} else if at := w.endIn(text); at >= 0 {
						change.Changes = []oneChange{{at, at, []string{w.newText() + " ", " " + w.newText()}[w.random.IntN(2)]}}
					}
				}
				if op == "upload blocks" {
					for index, one := range change.Changes {
						for one.From > 0 && one.From < len(text) && !utf8.RuneStart(text[one.From]) {
							one.From--
						}
						for one.To < len(text) && !utf8.RuneStart(text[one.To]) {
							one.To++
						}
						change.Changes[index] = oneChange{toUnits(text, one.From), toUnits(text, one.To), one.With}
					}
				}
				if op == "edit blocks" {
					atCharacters(block, change.Changes)
				}
				if overlap(change.Changes) {
					continue
				}
				key := op + " in a " + block.Type
				if strings.Contains(text, "[^note]") || strings.Contains(fmt.Sprint(change.Changes), "[^") {
					key += ", with a footnote"
				}
				if goSpelled {
					key += ", Go's spelling"
				}
				if call := strings.Index(text, "[^note]"); op == "upload blocks" && call >= 0 && w.random.IntN(6) == 0 {
					change.Changes = []oneChange{{toUnits(text, call), toUnits(text, call+len("[^note]")), ""}}
				}
				t := tallies[key]
				if t == nil {
					t = &tally{}
					tallies[key] = t
				}
				cut, cutErr := changeBlock(engine, op, block, text, change, all)
				if cutErr == nil && !cut.cut {
					t.changes++
					continue
				}
				change.uncut = true
				whole, wholeErr := changeBlock(engine, op, block, text, change, newClock())
				t.changes++
				if cutErr != nil && wholeErr != nil {
					t.refused++
					why, where, goTakes := whyRefused(engine, op, block, text, change)
					name := op + " in a " + block.Type + ": " + why
					r := refusals[name]
					if r == nil {
						r = &refusal{}
						refusals[name] = r
					}
					r.refused++
					if goTakes {
						if r.goTakes++; r.goTakes <= show {
							fmt.Printf("ONLY GO TAKES %s\n--- changed %v\n--- %s\n--- stored\n%s\n", name, change.Changes, where, text)
						}
					}
					continue
				}
				t.cut++
				if cut.pieces > 1 {
					t.several++
				}
				if cutErr == nil && wholeErr == nil {
					if texts, blocks := sameChange(engine, cut, whole, goSpelled, notes); texts && blocks {
						continue
					}
				}
				t.differ++
				if t.differ <= show {
					fmt.Printf("DIFFERS %s\n--- stored\n%s\n--- changed %v\n--- cut (%v)\n%s\n--- whole (%v)\n%s\n", key, text, change.Changes, cutErr, cut.text, wholeErr, whole.text)
				}
			}
		}
	}
	sum := map[string]int{}
	for _, key := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[key]
		sum["changes"] += t.changes
		sum["pieces"] += t.cut
		sum["differ"] += t.differ
		if only != nil {
			continue
		}
		fmt.Printf("CUT %s: changes %d, from pieces %d, from several %d, differ %d, refused both ways %d\n", key, t.changes, t.cut, t.several, t.differ, t.refused)
	}
	for _, note := range slices.Sorted(maps.Keys(all.notes)) {
		if strings.HasPrefix(note, noStretch) || strings.HasPrefix(note, tookStretch) {
			if only == nil {
				fmt.Printf("NOTE %s: %d\n", note, all.notes[note])
			}
			if where, ok := strings.CutPrefix(note, tookStretch); ok {
				sum[where] += all.notes[note]
			} else {
				sum[note] += all.notes[note]
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(refusals)) {
		if only == nil || refusals[key].goTakes > 0 {
			fmt.Printf("REFUSED %s: %d, the Go copy takes %d\n", key, refusals[key].refused, refusals[key].goTakes)
		}
	}
	return sum
}

func (w *writer) textblockIn(block *pmdoc.Node) (start, size int) {
	all := textblocksOf(block)
	if len(all) == 0 {
		return 0, 0
	}
	one := all[w.random.IntN(len(all))]
	return one.from, one.to - one.from
}

// textblocksOf gives the places of the letters of each textblock in a block, in units.
func textblocksOf(block *pmdoc.Node) []span {
	var all []span
	var walk func(node *pmdoc.Node, at int)
	walk = func(node *pmdoc.Node, at int) {
		if isText(node) && !slices.ContainsFunc(node.Children, isText) {
			all = append(all, span{at + 1, at + sizeOf(node) - 1})
			return
		}
		at++
		for _, child := range node.Children {
			walk(child, at)
			at += sizeOf(child)
		}
	}
	walk(block, 0)
	return all
}
