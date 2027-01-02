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
	From      int             `json:"from"`
	To        int             `json:"to"`
	With      string          `json:"with"`
	Footnotes []string        `json:"footnotes,omitempty"`
	Uncut     bool            `json:"uncut,omitempty"`
	PieceOnly bool            `json:"pieceOnly,omitempty"`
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
	Start   int     `json:"start"`
	Inner   rangeOf `json:"inner"`
	Written rangeOf `json:"written"`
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
}

type blockGiven struct {
	block  *pmdoc.Node
	text   string
	change changedBlock
}

// changeBlock has the engine change one block, and puts the answer in its place.
func changeBlock(engine *mdengine.Engine, op string, block *pmdoc.Node, text string, change changedBlock, c *clock) (writtenBlock, error) {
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
	narrowed := map[int]fewRows{}
	asked := make([]blockGiven, len(own))
	c.part("cut the rows", func() {
		for at, index := range own {
			small, rows, ok := fewRowsOf(given[index], op)
			if asked[at] = small; ok {
				narrowed[at] = rows
			}
		}
	})
	written, failures, err := askBlocks(engine, op, asked, c)
	if err != nil && len(narrowed) == 0 {
		return err
	}
	var again []int
	for at, index := range own {
		rows, small := narrowed[at]
		if err == nil && failures[at] == nil && small {
			if whole, ok := rows.into(written[at]); ok {
				out[index] = whole
				continue
			}
		}
		if small || err != nil {
			again = append(again, index)
			continue
		}
		if failures[at] != nil {
			return failures[at]
		}
		out[index] = written[at]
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

func askBlocks(engine *mdengine.Engine, op string, given []blockGiven, c *clock) ([]writtenBlock, []error, error) {
	r := request{Op: op, Blocks: make([]changedBlock, len(given))}
	c.part("hand over", func() {
		for index, one := range given {
			r.Blocks[index] = one.change
			r.Blocks[index].Block, r.Blocks[index].Markdown = blockJSON(one.block), one.text
		}
	})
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
		return nil, nil, err
	}
	c.steps(got.Steps)
	out, failures := make([]writtenBlock, len(given)), make([]error, len(given))
	c.part("place", func() {
		for index, one := range given {
			if one.change.PieceOnly && got.Parts[index].Piece == nil {
				continue
			}
			out[index], failures[index] = one.placed(got.Parts[index])
		}
	})
	return out, failures, nil
}

func (g blockGiven) placed(written writtenPart) (writtenBlock, error) {
	out := writtenBlock{}
	if !written.Same {
		return out, errReadsOtherwise
	}
	if written.Piece == nil {
		blocks := blocksOf(written.Content)
		if len(blocks) != 1 {
			return out, errSeveralBlocks
		}
		out.block, out.text = blocks[0], written.Markdown
		return out, nil
	}
	p := written.Piece
	from, to := p.Written.From, p.Written.To
	if !isASCII(g.text) {
		from, to = bytesAt(g.text, from, to)
	}
	out.cut = true
	out.text = g.text[:from] + written.Markdown + g.text[to:]
	out.block = replaceInline(g.block, p.Start, p.Inner.From, p.Inner.To, inlineOf(written.Content))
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
	switch w.random.IntN(12) {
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

// compareBlocks changes generated blocks at any place, inside marks too, and holds what the engine
// answers from a piece against what it answers from the whole block.
func compareBlocks(engine *mdengine.Engine, count int, seed uint64, show int) {
	w := &writer{random: rand.New(rand.NewPCG(seed, 11))}
	type tally struct{ changes, cut, differ, refused int }
	tallies := map[string]*tally{}
	notes := []string{"note"}
	for range count {
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: w.richBlock(), Footnotes: notes}}})
		if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
			continue
		}
		text := got.Parts[0].Markdown
		block := blocksOf(got.Parts[0].Content)[0]
		for _, op := range []string{"edit blocks", "upload blocks"} {
			for range 6 {
				change := changedBlock{With: w.newText(), Footnotes: notes}
				if op == "edit blocks" {
					start, size := w.textblockIn(block)
					if size == 0 {
						continue
					}
					change.From = start + w.random.IntN(size+1)
					change.To = min(change.From+w.random.IntN(24), start+size)
				} else {
					from := w.random.IntN(len(text) + 1)
					to := min(from+w.random.IntN(24), len(text))
					for from > 0 && from < len(text) && !utf8.RuneStart(text[from]) {
						from--
					}
					for to < len(text) && !utf8.RuneStart(text[to]) {
						to++
					}
					change.From, change.To = toUnits(text, from), toUnits(text, to)
				}
				key := op + " in a " + block.Type
				if strings.Contains(text, "[^note]") || strings.Contains(change.With, "[^") {
					key += ", with a footnote"
				}
				if call := strings.Index(text, "[^note]"); op == "upload blocks" && call >= 0 && w.random.IntN(6) == 0 {
					change.From, change.To, change.With = toUnits(text, call), toUnits(text, call+len("[^note]")), ""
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
					continue
				}
				t.cut++
				if cutErr == nil && wholeErr == nil && whole.text == cut.text && whole.block.Equal(cut.block) {
					continue
				}
				t.differ++
				if t.differ <= show {
					fmt.Printf("DIFFERS %s\n--- stored\n%s\n--- from %d to %d with %q\n--- cut (%v)\n%s\n--- whole (%v)\n%s\n", key, text, change.From, change.To, change.With, cutErr, cut.text, wholeErr, whole.text)
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[key]
		fmt.Printf("CUT %s: changes %d, from a piece %d, differ %d, refused both ways %d\n", key, t.changes, t.cut, t.differ, t.refused)
	}
}

func (w *writer) textblockIn(block *pmdoc.Node) (start, size int) {
	type found struct{ start, size int }
	var all []found
	var walk func(node *pmdoc.Node, at int)
	walk = func(node *pmdoc.Node, at int) {
		if isText(node) {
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
