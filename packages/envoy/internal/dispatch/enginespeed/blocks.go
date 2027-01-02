package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type changedBlock struct {
	Block     json.RawMessage `json:"block"`
	Markdown  string          `json:"markdown"`
	Changes   []oneChange     `json:"changes"`
	Footnotes []string        `json:"footnotes,omitempty"`
	Uncut     bool            `json:"uncut,omitempty"`
	PieceOnly bool            `json:"pieceOnly,omitempty"`
	Inside    *inside         `json:"inside,omitempty"`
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

type rangeOf struct {
	From int `json:"from"`
	To   int `json:"to"`
}

type cutPiece struct {
	Start    int               `json:"start"`
	Inner    rangeOf           `json:"inner"`
	Written  rangeOf           `json:"written"`
	Markdown string            `json:"markdown"`
	Content  []json.RawMessage `json:"content"`
}

func blockJSON(block *pmdoc.Node) json.RawMessage {
	out, err := pmdoc.ValidDocument{}.BlockJSON(block)
	check(err)
	return out
}

// bytesAt turns two places counted in UTF-16 units into places in bytes.
func bytesAt(text string, from, to int) (int, int) {
	first := -1
	unit := 0
	for at, char := range text {
		if unit == from && first < 0 {
			first = at
		}
		if unit >= to && first >= 0 {
			return first, at
		}
		unit += max(utf16.RuneLen(char), 1)
	}
	if first < 0 {
		first = len(text)
	}
	return first, len(text)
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

// replaced is block with the inline nodes of one range of one textblock replaced. start is the
// place of the textblock's content, counted as ProseMirror does, with the block at 0.
func replaceInline(block *pmdoc.Node, start, from, to int, nodes []*pmdoc.Node) *pmdoc.Node {
	position := 1
	path := []int{}
	at := block
	for position != start {
		inside := false
		for index, child := range at.Children {
			size := sizeOf(child)
			if start > position && start < position+size {
				path = append(path, index)
				position++
				at = child
				inside = true
				break
			}
			position += size
		}
		if !inside {
			panic("no textblock there")
		}
	}
	return withRuns(block, path, placeAt(at, from), placeAt(at, to), nodes)
}

func placeAt(block *pmdoc.Node, unit int) place {
	for run, child := range block.Children {
		size := sizeOf(child)
		if unit < size {
			at := 0
			for index, char := range child.Text {
				at = index
				if unit <= 0 {
					break
				}
				unit -= max(utf16.RuneLen(char), 1)
				at = index + utf8.RuneLen(char)
			}
			return place{Run: run, Byte: at}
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
}

// changeBlock has the engine change one block, and puts the answer in its place.
func changeBlock(engine *mdengine.Engine, op string, block *pmdoc.Node, text string, change changedBlock, c *clock) (writtenBlock, error) {
	if out, ok := changeInside(engine, op, blockGiven{block, text, change}, change.Footnotes, c); ok {
		return out, nil
	}
	out, err := changeBlocks(engine, op, 1, []blockGiven{{block, text, change}}, c)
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

// askBlocks asks for the changes of blocks in windows, and for the blocks whose windows do not give
// them once more as a whole.
func askBlocks(engine *mdengine.Engine, op string, given []blockGiven, c *clock) ([]writtenBlock, []error, error) {
	type share struct {
		windows []*window
		first   int
	}
	shares := make([]share, len(given))
	r := request{Op: op}
	c.part("find the windows", func() {
		for index, one := range given {
			shares[index] = share{windowsOf(one, op), len(r.Blocks)}
			for _, w := range shares[index].windows {
				r.Blocks = append(r.Blocks, w.given(one))
			}
			if shares[index].windows == nil {
				r.Blocks = append(r.Blocks, one.handed())
			}
		}
	})
	got, err := askChanged(engine, r, c)
	if err != nil {
		return nil, nil, err
	}
	out, failures := make([]writtenBlock, len(given)), make([]error, len(given))
	var again []int
	c.part("place", func() {
		for index, one := range given {
			own := shares[index]
			answered := got[own.first]
			if own.windows != nil {
				answered = writtenPart{Same: true}
				for at, w := range own.windows {
					part := got[own.first+at]
					if len(part.Pieces) != 1 {
						answered.Pieces = nil
						break
					}
					answered.Pieces = append(answered.Pieces, w.moved(part.Pieces[0]))
				}
			}
			switch {
			case len(answered.Pieces) > 0 || own.windows == nil && !one.change.PieceOnly:
				out[index], failures[index] = one.placed(answered)
			case !one.change.PieceOnly:
				again = append(again, index)
			}
		}
	})
	if len(again) == 0 {
		return out, failures, nil
	}
	c.count("asked again")
	r.Blocks = nil
	c.part("hand over", func() {
		for _, index := range again {
			r.Blocks = append(r.Blocks, given[index].handed())
		}
	})
	got, err = askChanged(engine, r, c)
	if err != nil {
		return nil, nil, err
	}
	c.part("place", func() {
		for at, index := range again {
			out[index], failures[index] = given[index].placed(got[at])
		}
	})
	return out, failures, nil
}

// handed is the change with its whole block.
func (g blockGiven) handed() changedBlock {
	out := g.change
	out.Block, out.Markdown = blockJSON(g.block), g.text
	return out
}

func askChanged(engine *mdengine.Engine, r request, c *clock) ([]writtenPart, error) {
	var encoded []byte
	c.part("request", func() { encoded = encodeRequest(r) })
	c.size("request bytes", len(encoded))
	var answered string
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

func (g blockGiven) placed(written writtenPart) (writtenBlock, error) {
	out := writtenBlock{}
	if !written.Same {
		return out, errReadsOtherwise
	}
	if len(written.Pieces) == 0 {
		blocks := blocksOf(written.Content)
		if len(blocks) != 1 {
			return out, errSeveralBlocks
		}
		out.block, out.text = blocks[0], written.Markdown
		return out, nil
	}
	out.cut, out.pieces, out.block = true, len(written.Pieces), g.block
	changes := make([]oneChange, len(written.Pieces))
	for index, p := range slices.Backward(written.Pieces) {
		changes[index] = oneChange{p.Written.From, p.Written.To, p.Markdown}
		out.block = replaceInline(out.block, p.Start, p.Inner.From, p.Inner.To, inlineOf(p.Content))
	}
	out.text = changedText(g.text, changes)
	return out, nil
}

func inlineOf(content []json.RawMessage) []*pmdoc.Node {
	if len(content) == 0 {
		return nil
	}
	var paragraph strings.Builder
	paragraph.WriteString(`{"type":"paragraph","content":[`)
	for index, node := range content {
		if index > 0 {
			paragraph.WriteByte(',')
		}
		paragraph.Write(node)
	}
	paragraph.WriteString("]}")
	return blocksOf([]json.RawMessage{json.RawMessage(paragraph.String())})[0].Children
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
	switch w.random.IntN(17) {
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

// compareBlocks changes generated blocks at any place, inside marks too, and holds what the engine
// answers from a piece against what it answers from the whole block.
func compareBlocks(engine *mdengine.Engine, count int, seed uint64, show int) {
	holdersFrom, windowsFrom = 1, 1
	w := &writer{random: rand.New(rand.NewPCG(seed, 11))}
	type tally struct{ changes, cut, several, differ, refused int }
	tallies := map[string]*tally{}
	notes := []string{"note"}
	type refusal struct{ refused, goTakes int }
	refusals := map[string]*refusal{}
	for range count {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: w.richBlock(), Footnotes: notes}}})
		if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
			continue
		}
		text := got.Parts[0].Markdown
		block := blocksOf(got.Parts[0].Content)[0]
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
				if len(change.Changes) > 1 && change.Changes[1].From < change.Changes[0].To {
					continue
				}
				key := op + " in a " + block.Type
				if strings.Contains(text, "[^note]") || strings.Contains(fmt.Sprint(change.Changes), "[^") {
					key += ", with a footnote"
				}
				if call := strings.Index(text, "[^note]"); op == "upload blocks" && call >= 0 && w.random.IntN(6) == 0 {
					change.Changes = []oneChange{{toUnits(text, call), toUnits(text, call+len("[^note]")), ""}}
				}
				t := tallies[key]
				if t == nil {
					t = &tally{}
					tallies[key] = t
				}
				cut, cutErr := changeBlock(engine, op, block, text, change, newClock())
				if cutErr == nil && !cut.cut {
					t.changes++
					continue
				}
				change.Uncut = true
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
				if cutErr == nil && wholeErr == nil && whole.text == cut.text && whole.block.Equal(cut.block) {
					continue
				}
				t.differ++
				if t.differ <= show {
					fmt.Printf("DIFFERS %s\n--- stored\n%s\n--- changed %v\n--- cut (%v)\n%s\n--- whole (%v)\n%s\n", key, text, change.Changes, cutErr, cut.text, wholeErr, whole.text)
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[key]
		fmt.Printf("CUT %s: changes %d, from pieces %d, from several %d, differ %d, refused both ways %d\n", key, t.changes, t.cut, t.several, t.differ, t.refused)
	}
	for _, key := range slices.Sorted(maps.Keys(refusals)) {
		fmt.Printf("REFUSED %s: %d, the Go copy takes %d\n", key, refusals[key].refused, refusals[key].goTakes)
	}
}

func (w *writer) textblockIn(block *pmdoc.Node) (start, size int) {
	type found struct{ start, size int }
	var all []found
	var walk func(node *pmdoc.Node, at int)
	walk = func(node *pmdoc.Node, at int) {
		if isText(node) && !slices.ContainsFunc(node.Children, isText) {
			all = append(all, found{at + 1, sizeOf(node) - 2})
			return
		}
		at++
		for _, child := range node.Children {
			walk(child, at)
			at += sizeOf(child)
		}
	}
	walk(block, 0)
	if len(all) == 0 {
		return 0, 0
	}
	one := all[w.random.IntN(len(all))]
	return one.start, one.size
}
