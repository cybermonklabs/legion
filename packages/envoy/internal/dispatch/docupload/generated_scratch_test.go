package docupload_test

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	pairs     = flag.Int("pairs", 500, "generated pairs")
	firstPair = flag.Uint64("first-pair", 0, "the first pair")
	engine    = flag.Bool("engine", false, "read with the editor's code")
)

func storedOf(markdown string) (*pmdoc.RenderedDocument, bool) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, false
	}
	text, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil || len(tree.Children) < 3 {
		return nil, false
	}
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: text, Offsets: offsets, Layout: layout}, true
}

var writtenLines = []string{
	"", "", "", "text", "more text", "- a", "* b", "+ c", "1. a", "2. b", "3) c", "-", "1.", " x", "  x", "   x", "    x", "\tx",
	"```", "```", "```go", "````", "~~~", "  ```", "    ```", "- ```", "``` a`b", ":::", ":::", "::::", ":::callout{}", "::::callout{}",
	":::plan_task{#t1}", ":::plan_task{#t2}", ":::note", "  :::", "  :::callout{}", "- :::callout{}", "[^1]: n", "[^2]: n", "[^a]: n", "  [^1]: n",
	"    [^1]: n", "> [^1]: n", "- [^1]: n", "[^1]: ```", "a[^1] b[^2] c[^a]", "[a]: /x", "[a", "b]: /y", "> [a]: /x", "- [x]: /y", "[a] [b] [x] [a b]", "> q", ">",
	"> - a", "> ```", "---", "***", "===", "- - -", "| a | b |", "| - | - |", "| 1 | 2 |", "| :- | -: |", "<div>", "<!--", "-->", "<b>", "# h", "  - x",
	"   - x", "    - x", "- [ ] x", "  text", "\\", "a  ", "&nbsp;", "***b***", "\x00", "a\rb", "b\r",
}

type generator struct {
	*rand.Rand
	texts  []string
	pieces []string
}

func newGenerator(t *testing.T) *generator {
	t.Helper()
	files, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("the corpus of pmdoc has %d files: %v", len(files), err)
	}
	g := &generator{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if len(text) > 4000 {
			continue
		}
		g.texts = append(g.texts, pmdoc.LineFeeds(string(text)))
		g.pieces = append(g.pieces, strings.SplitAfter(strings.TrimRight(pmdoc.LineFeeds(string(text)), "\n")+"\n\n", "\n\n")...)
	}
	return g
}

func (g *generator) piece() string {
	if g.IntN(3) == 0 {
		return writtenLines[g.IntN(len(writtenLines))] + "\n\n"
	}
	if piece := g.pieces[g.IntN(len(g.pieces))]; piece != "" {
		return piece
	}
	return "text\n\n"
}

func (g *generator) stored() (*pmdoc.RenderedDocument, bool) {
	var text strings.Builder
	for range 1 + g.IntN(3) {
		text.WriteString(strings.TrimRight(g.texts[g.IntN(len(g.texts))], "\n") + "\n\n")
		for range g.IntN(3) {
			text.WriteString(g.piece())
		}
	}
	stored := strings.TrimRight(text.String(), "\n") + "\n"
	return storedOf(stored)
}

func (g *generator) changed(text string) string {
	for range 1 + g.IntN(3) {
		text = g.change(text)
	}
	return pmdoc.LineFeeds(text)
}

func (g *generator) change(text string) string {
	if g.IntN(3) == 0 {
		pieces := strings.SplitAfter(text, "\n\n")
		from, to := g.IntN(len(pieces)), g.IntN(len(pieces))
		switch g.IntN(4) {
		case 0:
			pieces[from], pieces[to] = pieces[to], pieces[from]
		case 1:
			pieces[from] = ""
		case 2:
			pieces[from] += g.piece()
		default:
			pieces[to] += pieces[from]
			pieces[from] = ""
		}
		return strings.Join(pieces, "")
	}
	lines := strings.SplitAfter(text, "\n")
	at := g.IntN(len(lines))
	written := writtenLines[g.IntN(len(writtenLines))]
	switch g.IntN(10) {
	case 0, 1:
		lines[at] = ""
	case 2, 3:
		lines[at] = written + "\n"
	case 4, 5, 6:
		lines[at] += written + "\n"
	case 7:
		lines[at] = []string{" ", "  ", "    ", "\t", "> ", "- "}[g.IntN(6)] + lines[at]
	case 8:
		lines[at] = strings.TrimLeft(lines[at], " \t>-")
	default:
		lines[at] = "x" + lines[at]
	}
	return strings.Join(lines, "")
}

func TestGeneratedUploads(t *testing.T) {
	g := newGenerator(t)
	var codec doctext.Codec = doctext.Go()
	if *engine {
		codec = bunOf(t)
	}
	counts := map[string]int{}
	for pair := *firstPair; pair < *firstPair+uint64(*pairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 7))
		stored, ok := g.stored()
		if ok && *engine {
			if stored, ok = respelled(t, codec, stored.Markdown); ok {
				counts["stored"]++
			}
		}
		if !ok {
			counts["no stored text"]++
			continue
		}
		text := g.changed(stored.Markdown)
		got, err := docupload.Read(t.Context(), codec, stored, text)
		if err != nil {
			t.Fatal(err)
		}
		if got.Whole != nil {
			counts["whole: "+got.Why]++
			if got.Why == "a changed part does not read as it does in the document" && got.Whole.Refused == nil {
				counts["needless"]++
			}
			continue
		}
		counts["parts"]++
		readings, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: text, Source: doctext.Sent, Place: doctext.Whole, WriteBack: true}})
		if err != nil {
			t.Fatal(err)
		}
		whole := readings[0]
		tree, parts := assemble(stored, got)
		problem := ""
		switch {
		case whole.Refused != nil:
			problem = fmt.Sprintf("the whole text is refused: %v", whole.Refused)
		case withoutEmpty(strings.TrimRight(whole.Written.Markdown, "\n")+"\n") != withoutEmpty(parts):
			problem = fmt.Sprintf("the whole text stores\n%q\nthe parts store\n%q", whole.Written.Markdown, parts)
		case !(&pmdoc.Node{Type: "doc", Children: filled(whole.Blocks)}).Equal(&pmdoc.Node{Type: "doc", Children: filled(tree.Children)}):
			problem = "the blocks differ"
		}
		if problem != "" {
			if counts["different"]++; counts["different"] <= 6 {
				t.Errorf("pair %d: %s\nstored %q\nnew    %q", pair, problem, stored.Markdown, text)
			}
		}
	}
	t.Logf("%v", counts)
}

func filled(blocks []*pmdoc.Node) []*pmdoc.Node {
	var out []*pmdoc.Node
	for _, block := range blocks {
		if block.Type != "paragraph" || len(block.Children) > 0 {
			out = append(out, block)
		}
	}
	return out
}

func withoutEmpty(text string) string {
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	return strings.TrimLeft(text, "\n")
}

func respelled(t *testing.T, codec doctext.Codec, markdown string) (*pmdoc.RenderedDocument, bool) {
	for range 2 {
		readings, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}})
		if err != nil {
			t.Fatal(err)
		}
		r := readings[0]
		if r.Refused != nil || len(r.Blocks) < 3 {
			return nil, false
		}
		next := strings.TrimRight(r.Written.Markdown, "\n") + "\n"
		if next != markdown {
			markdown = next
			continue
		}
		tree := &pmdoc.Node{Type: "doc", Children: r.Blocks}
		pmdoc.EnsureBlockIDs(tree)
		stored := &pmdoc.RenderedDocument{Tree: tree, Markdown: markdown}
		for index, block := range r.Blocks {
			end := len(markdown)
			if index+1 < len(r.Written.Starts) {
				end = r.Written.Starts[index+1]
			}
			stored.Offsets = codec.(*bunCodec).offsets(block, markdown, r.Written.Starts[index], end, stored.Offsets)
		}
		return stored, true
	}
	return nil, false
}
