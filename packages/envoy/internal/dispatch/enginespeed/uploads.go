package main

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type reader interface {
	read(text string, c *clock) readPart
	name() string
}

type goReader struct{}

func (goReader) name() string { return "go" }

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
	var encoded []byte
	c.part("request", func() { encoded = encode(request{Op: "upload", Parts: []part{{Markdown: text, Whole: true}}}) })
	var answered string
	c.part("engine", func() {
		var err error
		answered, err = r.engine.Call(c.ctx(), encoded)
		check(err)
	})
	var out readPart
	c.part("decode", func() {
		got, err := decodeAnswer(answered)
		if err != nil {
			out.err = err
			return
		}
		c.steps(got.Steps)
		written := got.Parts[0]
		if !written.Same {
			out.err = fmt.Errorf("the engine's text reads back otherwise")
			return
		}
		if len(written.Content) == 0 {
			return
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
	})
	return out
}

type uploaded struct {
	blocks []*pmdoc.Node
	texts  []string
	err    error
	whole  string
	grown  int
}

func (s *subject) uploadWhole(r reader, text string, c *clock) uploaded {
	got := r.read(text, c)
	return uploaded{blocks: got.blocks, texts: got.texts, err: got.err}
}

func (s *subject) uploadParts(r reader, text string, stand bool, skip string, c *clock) uploaded {
	var places []stretch
	var why string
	c.part("find the change", func() { places, why = s.findStretches(text, skip) })
	if why != "" {
		out := s.uploadWhole(r, text, c)
		out.whole = why
		return out
	}
	out := uploaded{}
	type piece struct {
		first, end int
		blocks     []*pmdoc.Node
		texts      string
	}
	var pieces []piece
	for _, place := range places {
		before, after := 1, 1
		for {
			p := s.partOf(text, place, before, after, stand && before == 1 && after == 1, skip)
			got := r.read(p.text, c)
			lead, tail, blocks, texts := s.holds(p, got)
			if lead && tail || skip == "neighbours" && got.err == nil && blocks != nil {
				pieces = append(pieces, piece{place.first, place.end, blocks, texts})
				break
			}
			out.grown++
			if p.first-p.lead == 0 && p.end+p.tail == len(s.tops) || got.err != nil {
				whole := s.uploadWhole(r, text, c)
				whole.whole, whole.grown = "a part does not hold", out.grown
				return whole
			}
			if !lead {
				before = p.lead*2 + 1
			}
			if !tail {
				after = p.tail*2 + 1
			}
		}
	}
	c.part("put together", func() {
		at := 0
		for _, p := range pieces {
			for ; at < p.first; at++ {
				out.blocks, out.texts = append(out.blocks, s.tree.Children[at]), append(out.texts, s.text(at))
			}
			out.blocks = append(out.blocks, p.blocks...)
			if len(p.blocks) > 0 {
				out.texts = append(out.texts, p.texts)
			}
			at = p.end
		}
		for ; at < len(s.tops); at++ {
			out.blocks, out.texts = append(out.blocks, s.tree.Children[at]), append(out.texts, s.text(at))
		}
	})
	return out
}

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
	if strings.Join(a.texts, "\n\n") != strings.Join(b.texts, "\n\n") {
		return "the written text differs"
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
	case kind == 13 && depth == 0:
		return ":::callout{#c" + fmt.Sprint(w.random.IntN(1_000_000)) + " kind=\"note\"}\n" + w.block(2) + "\n\n" + w.words(4) + "\n:::"
	case kind == 14:
		return "<div>\n" + w.words(3) + "\n</div>"
	case kind == 15:
		return "---"
	case kind == 16:
		return w.words(3) + "[^one] " + w.words(2)
	case kind == 17:
		return "<!-- " + w.words(3) + " -->"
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

func compareUploads(engine *mdengine.Engine, count int, skip string, seed uint64, show int) {
	w := &writer{random: rand.New(rand.NewPCG(seed, 7))}
	silent := func() *clock { return newClock() }
	type tally struct{ uploads, parts, whole, grown, differ int }
	tallies := map[string]*tally{}
	whys := map[string]int{}
	for _, r := range []reader{goReader{}, engineReader{engine}} {
		for range count {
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
			text := w.mutate(s.rendered.Markdown)
			whole := s.uploadWhole(r, text, silent())
			for _, stand := range []bool{false, true} {
				key := r.name() + map[bool]string{false: ", with the neighbours", true: ", with a letter for a neighbour"}[stand]
				t := tallies[key]
				if t == nil {
					t = &tally{}
					tallies[key] = t
				}
				t.uploads++
				got := s.uploadParts(r, text, stand, skip, silent())
				if got.whole != "" {
					t.whole++
					whys[key+": "+got.whole]++
				} else {
					t.parts++
				}
				if got.grown > 0 {
					t.grown++
				}
				if difference := sameUpload(whole, got); difference != "" {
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
		fmt.Printf("UPLOADS %s, without rule %q: %d; read in parts %d, as a whole %d; a part grew in %d; differ from the whole %d\n", key, skip, t.uploads, t.parts, t.whole, t.grown, t.differ)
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
