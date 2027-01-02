package main

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type reader interface {
	read(text string, c *clock) readPart
	readAll(texts []string, c *clock) []readPart
	pieces(given []blockGiven, c *clock) []writtenBlock
	inside(block *pmdoc.Node, text string, notes []string) []span
	rules() ruleSigns
	name() string
}

type goReader struct{}

func (goReader) name() string { return "go" }

func (goReader) pieces([]blockGiven, *clock) []writtenBlock { return nil }

func (r goReader) readAll(texts []string, c *clock) []readPart {
	out := make([]readPart, len(texts))
	for index, text := range texts {
		out[index] = r.read(text, c)
	}
	return out
}

func (goReader) read(text string, c *clock) readPart {
	var tree *pmdoc.Node
	var err error
	c.part("read and read back", func() { tree, _, _, err = pmdoc.ParseWritten(text, nil) })
	if err != nil {
		return readPart{err: err}
	}
	if pmdoc.UploadTakesOut(tree) {
		tree = pmdoc.StripAnchorMarks(tree)
		pmdoc.StripServerOwnedAttrs(tree)
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	c.part("write", func() { markdown, offsets, _, err = pmdoc.RenderWithLayout(tree) })
	if err != nil {
		return readPart{err: err}
	}
	out := readPart{blocks: tree.Children}
	c.part("blocks", func() {
		at := make(map[string]span, len(offsets))
		for _, offset := range offsets {
			at[offset.ID] = span{offset.From, offset.To}
		}
		for _, block := range tree.Children {
			place := at[block.ID()]
			out.texts = append(out.texts, strings.TrimRight(markdown[place.from:place.to], "\n"))
		}
	})
	return out
}

type engineReader struct{ engine *mdengine.Engine }

func (engineReader) name() string { return "engine" }

func (r engineReader) read(text string, c *clock) readPart {
	return r.readAll([]string{text}, c)[0]
}

// pieces answers the changes inside one block that the engine makes from a piece of it. The others
// have no block.
func (r engineReader) pieces(given []blockGiven, c *clock) []writtenBlock {
	out := make([]writtenBlock, len(given))
	all := make([]int, len(given))
	for index := range all {
		all[index] = index
	}
	check(callBlocks(r.engine, "upload blocks", given, all, out, c))
	return out
}

// runsToTheEnd begins HTML that goes on to the end of a text, with its last line break, until it is closed.
var runsToTheEnd = regexp.MustCompile(`(?i)<(?:[!?]|script|pre|style|textarea)`)

// withoutLastBreak is the text without the line break at its end, which no other block holds. The engine
// writes none there, and where its writing has the bytes of the text, it does not read that writing again.
func withoutLastBreak(text string) string {
	if strings.HasSuffix(text, "\n\n") || runsToTheEnd.MatchString(text) {
		return text
	}
	return strings.TrimSuffix(text, "\n")
}

func (r engineReader) readAll(texts []string, c *clock) []readPart {
	asked := request{Op: "upload"}
	for _, text := range texts {
		asked.Parts = append(asked.Parts, part{Markdown: withoutLastBreak(text), Whole: true})
	}
	var encoded []byte
	c.part("request", func() { encoded = encodeRequest(asked) })
	c.request(len(encoded))
	for _, one := range asked.Parts {
		c.notes["signs of marks"] += marksIn(one.Markdown)
	}
	var answered string
	c.part("engine", func() {
		var err error
		answered, err = r.engine.Call(c.ctx(), encoded)
		check(err)
	})
	out := make([]readPart, len(texts))
	c.part("decode", func() {
		got, err := decodeAnswer(answered)
		if err != nil {
			for index := range out {
				out[index].err = err
			}
			return
		}
		c.steps(got.Steps)
		for index, written := range got.Parts {
			out[index] = partOfAnswer(written)
		}
	})
	return out
}

func partOfAnswer(written writtenPart) readPart {
	out := readPart{}
	if !written.Same {
		out.err = errReadsOtherwise
		return out
	}
	if len(written.Content) == 0 {
		return out
	}
	out.blocks = blocksOf(written.Content)
	lines := lineStarts(written.Markdown)
	for index, line := range written.Lines {
		end := len(written.Markdown)
		if index+1 < len(written.Lines) {
			end = lines[written.Lines[index+1]]
		}
		out.texts = append(out.texts, strings.TrimRight(written.Markdown[lines[line]:end], "\n"))
	}
	return out
}

type uploaded struct {
	pieces   int
	blocks   []*pmdoc.Node
	texts    []string
	markdown string
	err      error
	whole    string
	grown    int
	cut      int
	places   int
}

var errWithin = errors.New("the blocks of a typed block are not read as a whole document")

func (s *subject) uploadWhole(r reader, text string, c *clock) uploaded {
	if s.within {
		return uploaded{err: errWithin}
	}
	got := r.read(lineending.ToLF(text), c)
	return uploaded{blocks: got.blocks, texts: got.texts, err: got.err}
}

// smallBlock is the size in bytes up to which a block is read whole, with its neighbours, rather
// than searched for a piece.
const smallBlock = 256

// nextOf is the new text of the one stored block that a stretch changes, if no line around it changes.
func (s *subject) nextOf(text string, place stretch) (string, bool) {
	if place.end != place.first+1 {
		return "", false
	}
	lead, tail := "\n\n", "\n\n"
	if place.first == 0 {
		lead = s.rendered.Markdown[:s.tops[0].from]
	}
	if place.end == len(s.tops) {
		tail = s.rendered.Markdown[s.tops[place.first].to:]
	}
	next, before := strings.CutPrefix(text[place.from:place.to], lead)
	next, after := strings.CutSuffix(next, tail)
	return next, before && after
}

// insideBlock is a stretch that changes the text inside one stored block and no line around it.
func (s *subject) insideBlock(text string, place stretch) (blockGiven, bool) {
	next, ok := s.nextOf(text, place)
	if !ok || len(s.text(place.first)) <= smallBlock {
		return blockGiven{}, false
	}
	old := s.text(place.first)
	change := changedBlock{Changes: textChanges(old, next), Footnotes: s.notesOf(next), piecesOnly: true}
	return blockGiven{block: s.tree.Children[place.first], text: old, change: change}, true
}

func (s *subject) uploadParts(r reader, text string, letterFrom int, skip string, c *clock) uploaded {
	text = lineending.ToLF(text)
	var places []stretch
	var why string
	c.part("find the change", func() { places, why = s.findStretches(text, skip) })
	if why != "" {
		out := s.uploadWhole(r, text, c)
		out.whole = why
		return out
	}
	out := uploaded{places: len(places)}
	type done struct {
		blocks []*pmdoc.Node
		texts  []string
	}
	read := make([]*done, len(places))
	var inside []blockGiven
	var insideOf []int
	c.part("find the change", func() {
		if _, whole := r.(goReader); whole {
			return
		}
		for index, place := range places {
			if given, ok := s.insideBlock(text, place); ok {
				inside, insideOf = append(inside, given), append(insideOf, index)
			}
		}
	})
	for index, place := range places {
		if next, ok := s.nextOf(text, place); ok {
			block := s.tree.Children[place.first]
			if h := holderOf(r, block, s.text(place.first), s.notes); h != nil {
				if written, _, ok := h.upload(r, block, next, letterFrom, skip, c); ok && !s.afterAList(place.first, written.block) {
					out.cut, out.pieces = out.cut+1, out.pieces+written.pieces
					read[index] = &done{[]*pmdoc.Node{written.block}, []string{written.text}}
				}
			}
		}
	}
	for index := len(inside) - 1; index >= 0; index-- {
		if read[insideOf[index]] != nil {
			inside, insideOf = slices.Delete(inside, index, index+1), slices.Delete(insideOf, index, index+1)
		}
	}
	if len(inside) > 0 {
		for at, written := range r.pieces(inside, c) {
			if written.cut {
				out.cut, out.pieces = out.cut+1, out.pieces+written.pieces
				read[insideOf[at]] = &done{[]*pmdoc.Node{written.block}, []string{written.text}}
			}
		}
	}
	type around struct{ before, after int }
	reach := make([]around, len(places))
	for index := range reach {
		reach[index] = around{1, 1}
	}
	for {
		var open []int
		var parts []given
		var texts []string
		c.part("cut the parts", func() {
			for index, place := range places {
				if read[index] != nil {
					continue
				}
				near := reach[index]
				p := s.partOf(text, place, near.before, near.after, letterFrom, skip)
				open, parts, texts = append(open, index), append(parts, p), append(texts, p.text)
			}
		})
		if len(open) == 0 {
			break
		}
		for at, got := range r.readAll(texts, c) {
			index, p := open[at], parts[at]
			lead, tail, blocks := s.holds(r, p, got)
			if p.opening && len(got.texts) > 0 {
				got.texts = got.texts[1:]
			}
			if lead && tail || skip == "neighbours" && got.err == nil && blocks != nil {
				read[index] = &done{blocks, got.texts[p.lead : p.lead+len(blocks)]}
				continue
			}
			out.grown++
			if got.err != nil || !lead && p.lead == p.first || !tail && p.end+p.tail == len(s.tops) {
				whole := s.uploadWhole(r, text, c)
				whole.whole, whole.grown = "a part does not hold", out.grown
				return whole
			}
			if !lead {
				reach[index].before = p.lead*2 + 1
			}
			if !tail {
				reach[index].after = p.tail*2 + 1
			}
		}
	}
	c.part("put together", func() {
		at := 0
		for index, place := range places {
			for ; at < place.first; at++ {
				out.blocks, out.texts = append(out.blocks, s.tree.Children[at]), append(out.texts, s.text(at))
			}
			out.blocks = append(out.blocks, read[index].blocks...)
			out.texts = append(out.texts, read[index].texts...)
			at = place.end
		}
		for ; at < len(s.tops); at++ {
			out.blocks, out.texts = append(out.blocks, s.tree.Children[at]), append(out.texts, s.text(at))
		}
		r.rules().spell(out.blocks, out.texts, s.within)
		out.markdown = strings.Join(out.texts, "\n\n") + "\n"
	})
	if len(out.blocks) > 0 && beginsWithFEFF(out.blocks[0]) || len(s.tree.Children) > 0 && beginsWithFEFF(s.tree.Children[0]) {
		whole := s.uploadWhole(r, text, c)
		whole.whole = "the text begins with U+FEFF"
		return whole
	}
	if _, copied := r.(goReader); copied && !s.within && len(out.blocks) > 0 && out.blocks[0].Type == "hr" && (len(s.tree.Children) == 0 || out.blocks[0] != s.tree.Children[0]) {
		whole := s.uploadWhole(r, text, c)
		whole.whole = "the text opens with a rule"
		return whole
	}
	return out
}

var mintedID = regexp.MustCompile(`\{#e-\d+ `)

func withoutIDs(text string) string { return mintedID.ReplaceAllString(text, "{#e- ") }

// otherSpelling is the difference between two uploads that give the same blocks. A writer can spell an
// unchanged block otherwise after the block before it has changed.
const otherSpelling = "the written text differs"

func sameUpload(a, b uploaded) string {
	switch {
	case (a.err == nil) != (b.err == nil):
		return fmt.Sprintf("one is refused: %v against %v", a.err, b.err)
	case a.err != nil:
		return ""
	case len(a.blocks) != len(b.blocks):
		return fmt.Sprintf("%d blocks against %d", len(a.blocks), len(b.blocks))
	}
	for index := range a.blocks {
		if !a.blocks[index].Equal(b.blocks[index]) {
			return fmt.Sprintf("block %d, a %s, differs", index, a.blocks[index].Type)
		}
	}
	if withoutIDs(strings.Join(a.texts, "\n\n")) != withoutIDs(strings.Join(b.texts, "\n\n")) {
		return otherSpelling
	}
	return ""
}

var oddLines = []string{
	"```", "~~~", "---", "===", "***", ":::", "::::", ":::callout{#c9 kind=\"note\"}", "- item", "* item", "+ item", "1. item", "1) item", "  more", "    code", "\tcode",
	"[^one]: another note", "[place]: https://example.com/place", "<div>", "</div>", "<!-- remark", "-->", "|a|b|", "|---|---|", "> quoted", "", "", "", "# Heading", "text",
	"a [place] and [^one]", "- [ ] task", "\ufefftext", "&nbsp;", "a\\", "<b>x</b>", "$$", "--", "- ", "1. ", ">",
}

func (w *writer) block(depth int) string {
	nest := func(text, first, rest string) string {
		return first + strings.ReplaceAll(text, "\n", "\n"+rest)
	}
	switch kind := w.random.IntN(20); {
	case kind < 5:
		return w.words(3+w.random.IntN(9)) + " `" + w.word() + "` **" + w.word() + "**."
	case kind == 5:
		return strings.Repeat("#", 1+w.random.IntN(4)) + " " + w.words(2)
	case kind < 9:
		marker := []string{"- ", "* ", "1. "}[w.random.IntN(3)]
		loose := "\n"
		if w.random.IntN(4) == 0 {
			loose = "\n\n"
		}
		var items []string
		for index := range 1 + w.random.IntN(5) {
			if marker == "1. " {
				items = append(items, nest(w.words(3), fmt.Sprintf("%d. ", index+1), "   "))
				continue
			}
			text := w.words(3)
			if depth < 2 && w.random.IntN(4) == 0 {
				text += "\n" + w.block(depth+1)
			}
			if w.random.IntN(6) == 0 {
				text = "[ ] " + text
			}
			items = append(items, nest(text, marker, "  "))
		}
		return strings.Join(items, loose)
	case kind < 11:
		rows := []string{"| " + w.word() + " | " + w.word() + " |", "| --- | --- |"}
		for range 1 + w.random.IntN(5) {
			rows = append(rows, "| "+w.words(2)+" | `"+w.word()+"` |")
		}
		return strings.Join(rows, "\n")
	case kind == 11:
		return "```go\n" + w.words(3) + "\n\n- " + w.word() + "\n```"
	case kind == 12 && depth < 2:
		return nest(w.block(depth+1), "> ", "> ")
	case (kind == 13 || kind == 9) && depth == 0:
		return w.typedBlock(func(paragraphs bool) string {
			if paragraphs {
				return w.words(4+w.random.IntN(20)) + " `" + w.word() + "`"
			}
			return w.block(1)
		})
	case kind == 14:
		return "<div>\n" + w.words(3) + "\n</div>"
	case kind == 15:
		return "---"
	case kind == 16:
		return w.words(3) + "[^one] " + w.words(2)
	case kind == 17:
		return "<!-- " + w.words(3) + " -->"
	case kind == 18 && depth == 0:
		markers := [][2]string{{"- ", "* "}, {"1. ", "1) "}}[w.random.IntN(2)]
		var lists []string
		for index := range 3 + w.random.IntN(4) {
			marker := markers[index%2]
			lists = append(lists, marker+w.words(2)+"\n"+marker+w.words(2))
		}
		return strings.Join(lists, "\n\n")
	default:
		return w.words(4+w.random.IntN(20)) + "\n" + w.words(3)
	}
}

func (w *writer) mutate(text string) string {
	lines := strings.Split(text, "\n")
	for range 1 + w.random.IntN(3) {
		if len(lines) == 0 {
			break
		}
		at := w.random.IntN(len(lines))
		odd := oddLines[w.random.IntN(len(oddLines))]
		switch w.random.IntN(11) {
		case 0, 1:
			lines = slices.Delete(lines, at, at+1)
		case 2, 3:
			lines = slices.Insert(lines, at, odd)
		case 4:
			lines = slices.Insert(lines, at, "", odd, "")
		case 5:
			lines[at] = odd
		case 6:
			words := strings.Split(lines[at], " ")
			words[w.random.IntN(len(words))] = w.word()
			lines[at] = strings.Join(words, " ")
		case 7:
			other := w.random.IntN(len(lines))
			lines[at], lines[other] = lines[other], lines[at]
		case 8:
			lines = slices.Insert(lines, at, lines[w.random.IntN(len(lines))])
		case 9:
			lines[at] = []string{"  ", "> ", "- ", "    ", ""}[w.random.IntN(5)] + lines[at]
		case 10:
			end := min(at+1+w.random.IntN(6), len(lines))
			lines = slices.Delete(lines, at, end)
		}
	}
	return strings.Join(lines, "\n")
}

// lastBlocks are texts that stand last in a document or in a typed block: those whose last line break
// could belong to them, and those that end with blanks.
var lastBlocks = []string{
	"```\none road\n```", "```\none road", "```\none road\n", "~~~\none road", "```", "$$\nx^2\n$$", "$$\nx^2", "$$",
	"| a | b |\n| --- | --- |\n| one | road |", "| a |\n| --- |", "| a |\n| --- |\n| one", "- one\n- road", "- one\n-", "- one\n- ", "1. one\n\n   road", "- ```\n  one road", "- [ ]",
	"<!-- one road", "<!--\none\n\nroad", "<!-- one road -->", "<?one road", "<!DOCTYPE html", "<div>\none road\n</div>", "<div>\none road", "<div", "<script>\none road", "<pre>\none road", "<style>one\n\nroad", "<textarea>", "one <!-- road",
	"[^one]: one road", "[^one]: one\n\n    road", "[^one]:", "[one]: https://example.com", "[one]:", "[one]: <https://example.com> \"one\nroad",
	"one road\\", "one road  ", "one road ", "one road\t", "\tone road", "    one road\n    ", "one road\r", "one\r\nroad\r", "- one\r\n- road\r", "```\r\none road\r", "one road&nbsp;", "one road<br>",
	"> one road", "> one\nroad", "> ", "> ```\n> one road", "#", "# one road #", "one road\n---", "one road\n===", "one road\n-", "---", "**one road", "`one road", "[one road](", "![one](road)", "one road\u00a0", "one road\u2028",
}

// withLastBlock puts a text at the end of a document or of one of its typed blocks.
func (w *writer) withLastBlock(text string, last int) string {
	between := []string{"\n\n", "\n\n", "\n"}[w.random.IntN(3)]
	var closes []int
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if line == ":::" {
			closes = append(closes, index)
		}
	}
	if len(closes) > 0 && w.random.IntN(2) == 0 {
		at := closes[w.random.IntN(len(closes))]
		return strings.TrimRight(strings.Join(lines[:at], "\n"), "\n") + between + lastBlocks[last] + "\n" + strings.Join(lines[at:], "\n")
	}
	return strings.TrimRight(text, "\n") + between + lastBlocks[last] + "\n"
}

func compareUploads(engine *mdengine.Engine, count int, skip string, seed uint64, show int) {
	holdersFrom, seatsFrom, seatsShare = 1, 1, 0
	w := &writer{random: rand.New(rand.NewPCG(seed, 7))}
	silent := func() *clock { return newClock() }
	type tally struct{ uploads, parts, whole, grown, differ, cut int }
	tallies := map[string]*tally{}
	whys := map[string]int{}
	ended, endedWhole, endedDiffer := make([]int, len(lastBlocks)), make([]int, len(lastBlocks)), make([]int, len(lastBlocks))
	for _, r := range []reader{goReader{}, engineReader{engine}} {
		for index := range 2 * count {
			var blocks []string
			for range 2 + w.random.IntN(9) {
				blocks = append(blocks, w.block(0))
			}
			if w.random.IntN(2) == 0 {
				blocks = append(blocks, "[^one]: "+w.words(3))
			}
			s := newSubjectOf(r, strings.Join(blocks, "\n\n")+"\n")
			if s == nil {
				whys["no stored text"]++
				continue
			}
			text, last := w.mutate(s.rendered.Markdown), -1
			if index >= count {
				last = index % len(lastBlocks)
				text = w.withLastBlock(s.rendered.Markdown, last)
			}
			whole := s.uploadWhole(r, text, silent())
			for _, letterFrom := range []int{1 << 30, 0} {
				key := r.name() + map[bool]string{false: ", with the neighbours", true: ", with a letter for a paragraph beside it"}[letterFrom == 0]
				t := tallies[key]
				if t == nil {
					t = &tally{}
					tallies[key] = t
				}
				t.uploads++
				got := s.uploadParts(r, text, letterFrom, skip, silent())
				if got.whole != "" {
					t.whole++
					whys[key+": "+got.whole]++
				} else {
					t.parts++
				}
				if got.grown > 0 {
					t.grown++
				}
				if got.cut > 0 {
					t.cut++
				}
				difference := sameUpload(whole, got)
				if difference == otherSpelling {
					difference = sameUpload(whole, s.uploadWhole(r, strings.Join(got.texts, "\n\n")+"\n", silent()))
				}
				if last >= 0 && r.name() != (goReader{}).name() {
					ended[last]++
					if got.whole != "" {
						endedWhole[last]++
					}
					if difference != "" {
						endedDiffer[last]++
					}
				}
				if difference != "" {
					t.differ++
					if t.differ <= show {
						fmt.Printf("DIFFERS %s: %s\n--- stored\n%s\n--- new\n%s\n--- parts\n%s\n--- whole\n%s\n---\n", key, difference, s.rendered.Markdown, text, strings.Join(got.texts, "\n\n"), strings.Join(whole.texts, "\n\n"))
					}
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[key]
		fmt.Printf("UPLOADS %s, without rule %q: %d; read in parts %d, as a whole %d; a part grew in %d; a piece in %d; differ from the whole %d\n", key, skip, t.uploads, t.parts, t.whole, t.grown, t.cut, t.differ)
	}
	for index, text := range lastBlocks {
		fmt.Printf("LAST %q: uploads %d, as a whole %d, differ %d\n", text, ended[index], endedWhole[index], endedDiffer[index])
	}
	for _, why := range slices.Sorted(maps.Keys(whys)) {
		fmt.Printf("WHY %s: %d\n", why, whys[why])
	}
}

func newSubjectOf(r reader, text string) *subject {
	got := r.read(text, newClock())
	if got.err != nil {
		return nil
	}
	s := &subject{tree: &pmdoc.Node{Type: "doc", Children: got.blocks}}
	var out strings.Builder
	for index, block := range got.texts {
		if index > 0 {
			out.WriteString("\n\n")
		}
		s.tops = append(s.tops, span{out.Len(), out.Len() + len(block)})
		out.WriteString(block)
	}
	out.WriteString("\n")
	s.rendered = &pmdoc.RenderedDocument{Tree: s.tree, Markdown: out.String()}
	s.index()
	again := r.read(s.rendered.Markdown, newClock())
	if again.err != nil || len(again.blocks) != len(got.blocks) || strings.Join(again.texts, "\n\n") != strings.Join(got.texts, "\n\n") {
		return nil
	}
	s.tree.Children = again.blocks
	return s
}
