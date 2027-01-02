package docupload_test

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	if again, err := pmdoc.Parse(text); err != nil || !again.Equal(tree) {
		return nil, false
	}
	_, _ = offsets, layout
	readings, err := doctext.Go().Read(context.Background(), []doctext.Piece{{Markdown: text, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		return nil, false
	}
	var starts []int
	for _, block := range layout.Blocks() {
		starts = append(starts, block.From)
	}
	return pmdoc.LayoutOf(pmdoc.ServedSchema(), text, tree.Children, starts, offsets, pmdoc.TextCounts(readings[0].Counts))
}

var needless int

var (
	listMarker = regexp.MustCompile(`(?m)^([> ]*(?:\[\^[^\]\n]*\]: +)?(?:(?:[-*+]|[0-9]+[.)]) +)*)[*+](\s)`)
	listNumber = regexp.MustCompile(`(?m)^([> ]*(?:\[\^[^\]\n]*\]: +)?(?:(?:[-*+]|[0-9]+[.)]) +)*[0-9]+)\)(\s)`)
)

func oneMarker(text string) string {
	for {
		next := listNumber.ReplaceAllString(listMarker.ReplaceAllString(text, "$1-$2"), "$1.$2")
		if next == text {
			return text
		}
		text = next
	}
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
		kind, problem := compared(t, codec, stored, text)
		counts[kind]++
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
		if r.Refused != nil || r.Written == nil || !r.Written.Same || len(r.Blocks) < 3 {
			return nil, false
		}
		next := strings.TrimRight(r.Written.Markdown, "\n") + "\n"
		if next != markdown {
			markdown = next
			continue
		}
		tree := &pmdoc.Node{Type: "doc", Children: r.Blocks}
		pmdoc.EnsureBlockIDs(tree)
		written, err := codec.Write(t.Context(), []doctext.Run{{Blocks: tree.Children, Place: doctext.Whole}})
		if err != nil {
			t.Fatal(err)
		}
		if len(written[0].Offsets) != len(r.Written.Offsets) {
			t.Logf("written alone, %d blocks have a place, and read and written %d: %q\n%+v\n%+v", len(written[0].Offsets), len(r.Written.Offsets), markdown, written[0].Offsets, r.Written.Offsets)
		}
		if !written[0].Same || strings.TrimRight(written[0].Markdown, "\n")+"\n" != markdown {
			return nil, false
		}
		if again, err := doctext.Go().Read(t.Context(), []doctext.Piece{{Markdown: markdown, Source: doctext.Sent, Place: doctext.Whole}}); err != nil || again[0].Refused != nil {
			return nil, false
		}
		return pmdoc.LayoutOf(pmdoc.ServedSchema(), markdown, tree.Children, written[0].Starts, written[0].Offsets, pmdoc.TextCounts(written[0].Counts))
	}
	return nil, false
}

func compared(t *testing.T, codec doctext.Codec, stored *pmdoc.RenderedDocument, text string, sums ...[]byte) (kind, problem string) {
	got, err := docupload.Read(t.Context(), codec, stored, text, func() ([][]byte, error) { return sums, nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Whole != nil {
		if got.Why == "a changed part does not read as it does in the document" && got.Whole.Refused == nil {
			if needless++; needless <= 4 {
				t.Logf("needless whole\nstored %q\nnew    %q", stored.Markdown, text)
			}
			return "needless whole", ""
		}
		return "whole: " + got.Why, ""
	}
	kind = "parts"
	if got.Why != "" {
		kind = "stored blocks beside the whole: " + got.Why
	}
	for _, change := range got.Changes {
		if change.Inside != nil {
			kind = "parts inside a block"
		}
	}
	readings, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: text, Source: doctext.Sent, Place: doctext.Whole, WriteBack: true}})
	if err != nil {
		t.Fatal(err)
	}
	whole := docupload.Reading{Whole: &readings[0]}
	wantDocument, refused := (*pmdoc.RenderedDocument)(nil), refusalOf(whole)
	if refused == "" {
		if wantDocument, err = made(t, codec, stored, whole); err != nil {
			refused = err.Error()
		}
	}
	gotDocument, err := made(t, codec, stored, got)
	if refused != "" {
		if err != nil {
			return "refused by both", ""
		}
		if pmdoc.AskWrittenContentError(stored.Tree) != nil {
			return "a broken question that stays", ""
		}
		return kind, "the whole text is refused: " + refused
	}
	if err != nil {
		return kind, fmt.Sprintf("the parts are refused: %v", err)
	}
	wantTree, want, tree, parts := wantDocument.Tree, wantDocument.Markdown, gotDocument.Tree, gotDocument.Markdown
	if want == parts && wantDocument.Layout.Reading() != gotDocument.Layout.Reading() {
		return kind, fmt.Sprintf("the text is measured as %+v, and its parts as %+v", wantDocument.Layout.Reading(), gotDocument.Layout.Reading())
	}
	want, parts = withoutEmpty(strings.TrimRight(withNames(want, text, wantTree), "\n")+"\n"), withoutEmpty(withNames(parts, text, tree))
	if oneMarker(want) == oneMarker(parts) {
		if want != parts {
			kind += ", with another list marker"
		}
	} else {
		if strings.ReplaceAll(oneMarker(want), "\\", "") != strings.ReplaceAll(oneMarker(parts), "\\", "") {
			return kind, "the whole text stores the first\n" + apart(want, parts)
		}
		again, err := codec.Read(t.Context(), []doctext.Piece{{Markdown: want, Source: doctext.Stored, Place: doctext.Whole}, {Markdown: parts, Source: doctext.Stored, Place: doctext.Whole}})
		if err != nil {
			t.Fatal(err)
		}
		if again[0].Refused != nil || again[1].Refused != nil || !(&pmdoc.Node{Type: "doc", Children: again[0].Blocks}).Equal(&pmdoc.Node{Type: "doc", Children: again[1].Blocks}) {
			return kind, "the whole text stores the first, and the two read differently\n" + apart(want, parts)
		}
		kind += ", with other escapes"
	}
	if !(&pmdoc.Node{Type: "doc", Children: filled(wantTree.Children)}).Equal(&pmdoc.Node{Type: "doc", Children: filled(tree.Children)}) {
		return kind, "the blocks differ"
	}
	return kind, ""
}

func withNames(markdown, uploaded string, tree *pmdoc.Node) string {
	named := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); pmdoc.IsTypedBlock(node.Type) && !strings.Contains(uploaded, "#"+id) {
			named++
			name := fmt.Sprintf("given-%d", named)
			markdown = strings.ReplaceAll(markdown, "{#"+id, "{#"+name)
			node.SetID(name)
		}
		return true
	})
	return markdown
}

var largeWords = strings.Fields("the page shows each open question with its *own* answer and **two** links to `code` or [a place](https://example.com/p) while nobody waits for caf\u00e9 \U0001f600 numbers 12 and 7, so it ends here. Then a new sentence begins_here with snake_case words (in brackets) or \\* stars; \"quotes\" too")

func (g *generator) sentence(words int) string {
	out := make([]string, words)
	for index := range out {
		out[index] = largeWords[g.IntN(len(largeWords))]
	}
	return "Say " + strings.Join(out, " ") + "."
}

func (g *generator) large() string {
	items := func(marker string) string {
		var out []string
		for range 50 + g.IntN(50) {
			out = append(out, marker+g.sentence(4+g.IntN(20)))
			if g.IntN(6) == 0 {
				out = append(out, strings.Repeat(" ", len(marker))+"- "+g.sentence(5))
			}
		}
		return strings.Join(out, "\n")
	}
	switch g.IntN(7) {
	case 0, 1:
		return g.sentence(700 + g.IntN(700))
	case 2:
		return items("- ")
	case 3:
		return items("1. ")
	case 4:
		return "> " + g.sentence(700) + "\n>\n> " + g.sentence(20)
	case 5:
		return ":::callout{#c" + fmt.Sprint(g.IntN(1000000)) + " kind=\"note\"}\n" + g.sentence(300) + "\n\n" + items("- ") + "\n\n" + g.sentence(10) + "\n:::"
	}
	rows := []string{"| Name | Words |", "| --- | --- |"}
	for range 10 + g.IntN(20) {
		rows = append(rows, "| "+g.sentence(3)+" | "+g.sentence(30)+" |")
	}
	return strings.Join(rows, "\n")
}

func (g *generator) wordsChanged(text string) string {
	for range 1 + g.IntN(3) {
		spaces := strings.Count(text, " ")
		at, skip := 0, g.IntN(spaces)
		for range skip {
			at += strings.IndexByte(text[at:], ' ') + 1
		}
		end := at
		for range g.IntN(4) {
			if space := strings.IndexByte(text[end:], ' '); space >= 0 {
				end += space + 1
			}
		}
		with := []string{"", "new ", "two new words ", "**bold** ", "a\n", "\n\n", "- ", "x", "*", "`", "[^1] ", "1. ", "| ", "\\"}[g.IntN(14)]
		text = text[:at] + with + text[end:]
	}
	return text
}

func TestGeneratedLargeBlocks(t *testing.T) {
	g := newGenerator(t)
	var codec doctext.Codec = doctext.Go()
	if *engine {
		codec = bunOf(t)
	}
	counts := map[string]int{}
	for pair := *firstPair; pair < *firstPair+uint64(*pairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 11))
		blocks := make([]string, 3+g.IntN(4))
		for index := range blocks {
			blocks[index] = g.large()
		}
		markdown := strings.Join(blocks, "\n\n") + "\n"
		stored, ok := storedOf(markdown)
		if ok && *engine {
			stored, ok = respelled(t, codec, stored.Markdown)
		}
		if !ok {
			counts["no stored text"]++
			continue
		}
		stored.Layout = stored.Layout.WithEditorBytes(wholeBlocksOf(stored))
		text := g.wordsChanged(stored.Markdown)
		kind, problem := compared(t, codec, stored, text)
		if counts[kind]++; problem != "" {
			if counts["different"]++; counts["different"] <= 4 {
				t.Errorf("pair %d, read in %s: %s\n%s", pair, kind, problem, apart(stored.Markdown, text))
			}
		}
	}
	t.Logf("%v %v", counts, tally)
}

var spellings = [][2]string{
	{"\n- ", "\n* "}, {"\n- ", "\n+ "}, {"\n- ", "\n-   "}, {"\n* ", "\n- "}, {"\n1. ", "\n1) "}, {"| --- |", "|---|"}, {"**", "__"}, {"*", "_"}, {"\\_", "_"}, {"\\[", "["}, {"\\*", "*"},
	{"***", "---"}, {"```", "~~~"}, {"```", "````"}, {"\n> ", "\n>"}, {"]: ", "]:   "}, {" | ", "  |  "}, {"\n  ", "\n   "}, {"\\", ""},
}

func (g *generator) spelled(text string) string {
	pieces := strings.Split(text, "\n\n")
	for index, piece := range pieces {
		if g.IntN(3) == 0 {
			continue
		}
		spelling := spellings[g.IntN(len(spellings))]
		pieces[index] = strings.ReplaceAll("\n"+piece, spelling[0], spelling[1])[1:]
	}
	return strings.Join(pieces, "\n\n")
}

func TestGeneratedSpellings(t *testing.T) {
	g := newGenerator(t)
	var codec doctext.Codec = doctext.Go()
	if *engine {
		codec = bunOf(t)
	}
	counts := map[string]int{}
	kept, again, without := 0, 0, 0
	long := strings.Repeat("The *quokka* sleeps. ", 300) + "End."
	for pair := *firstPair; pair < *firstPair+uint64(*pairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 13))
		stored, ok := g.stored()
		if ok {
			pieces := strings.Split(strings.TrimRight(stored.Markdown, "\n"), "\n\n")
			stored, ok = storedOf(strings.Join(slices.Insert(pieces, g.IntN(len(pieces)+1), long), "\n\n") + "\n")
		}
		if ok && *engine {
			stored, ok = respelled(t, codec, stored.Markdown)
		}
		if !ok {
			counts["no stored text"]++
			continue
		}
		first := strings.Replace(g.spelled(stored.Markdown), "*quokka*", "_quokka_", 1)
		reading, err := docupload.Read(t.Context(), codec, stored, first, func() ([][]byte, error) { return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		kept += len(reading.Alike)
		for _, text := range []string{first, g.changed(first)} {
			kind, problem := compared(t, codec, stored, text, reading.Alike...)
			counts[kind]++
			if problem != "" {
				if counts["different"]++; counts["different"] <= 6 {
					t.Errorf("pair %d: %s\nstored %q\nfirst  %q\nnew    %q", pair, problem, shortened(stored.Markdown, long), shortened(first, long), shortened(text, long))
				}
			}
			for bytes, sums := range map[*int][][]byte{&again: reading.Alike, &without: nil} {
				asked := &counted{Codec: codec}
				if _, err := docupload.Read(t.Context(), asked, stored, text, func() ([][]byte, error) { return sums, nil }); err != nil {
					t.Fatal(err)
				}
				*bytes += asked.bytes()
			}
		}
	}
	t.Logf("%v; %d sums, %d KB read with them and %d KB without", counts, kept, again>>10, without>>10)
}

func shortened(text, long string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, long, "LONG"), strings.Replace(long, "*quokka*", "_quokka_", 1), "LONG_")
}

func apart(was, is string) string {
	from := 0
	for from < min(len(was), len(is)) && was[from] == is[from] {
		from++
	}
	to := 0
	for to < min(len(was), len(is))-from && was[len(was)-1-to] == is[len(is)-1-to] {
		to++
	}
	short := func(text string) string {
		words := text[max(0, from-120):min(len(text), len(text)-to+120)]
		return words[:min(len(words), 1200)]
	}
	return fmt.Sprintf("  one %q\n  two %q", short(was), short(is))
}

var itemTexts = []string{
	"text", "text", "more **text**", "`code` and text", "", "[ ] open", "[x] done", "# h", "> q", "- a", "- a\n- b", "1. a", "```\nx\n```", "```\nx\n\ny\n```", "```\n```",
	"a[^1]", "[^1]: n", "| a |\n| - |\n| b |", "***", "x  \ny", ":::callout{#c9}\nz\n:::", "a\n\n  b", "a\n\nb", "a\n- b", "a\n\n- b\n\n- c", "<div>", "<!-- x", "a\nb", "[x]: /y", "[x]", "*x*", "_x_", "a_b",
}

func (g *generator) item(marker string) string {
	text := itemTexts[g.IntN(len(itemTexts))]
	if g.IntN(4) == 0 {
		text += "\n" + itemTexts[g.IntN(len(itemTexts))]
	}
	lines := strings.Split(text, "\n")
	for index := range lines {
		if index > 0 && lines[index] != "" {
			lines[index] = strings.Repeat(" ", len(marker)) + lines[index]
		}
	}
	return strings.TrimRight(marker+strings.Join(lines, "\n"), " ")
}

func (g *generator) withList() (string, string) {
	gap, numbered := []string{"\n", "\n", "\n\n"}[g.IntN(3)], g.IntN(3) == 0
	items := make([]string, 2+g.IntN(9))
	first := 1 + 7*g.IntN(2)
	for index := range items {
		marker := "- "
		if numbered {
			marker = fmt.Sprintf("%d. ", first+index)
		}
		items[index] = g.item(marker)
	}
	list := strings.Join(items, gap)
	switch g.IntN(6) {
	case 0:
		return list + "\n\ntext\n\n" + g.piece() + "text\n", gap
	case 1:
		return "text\n\n" + g.piece() + "text\n\n" + list + "\n", gap
	case 2:
		return "text\n\n:::callout{#c1}\n" + list + "\n:::\n\ntext\n", gap
	case 3:
		return "text\n\n* a\n* b\n\n" + list + "\n\ntext\n", gap
	}
	return "text\n\n" + list + "\n\ntext\n\n[^1]: n\n", gap
}

var itemStart = regexp.MustCompile(`^(?:[-*]|[0-9]+[.)])(?: |$)`)

func (g *generator) withOtherItems(text, gap string) string {
	lines := strings.Split(text, "\n")
	var starts []int
	for index, line := range lines {
		if itemStart.MatchString(line) {
			starts = append(starts, index)
		}
	}
	if len(starts) == 0 {
		return g.change(text)
	}
	at := g.IntN(len(starts))
	marker, _, _ := strings.Cut(lines[starts[at]], " ")
	added := append(strings.Split(g.item(marker+" "), "\n"), make([]string, len(gap)-1)...)
	switch g.IntN(7) {
	case 0, 1:
		lines = slices.Insert(lines, starts[at], added...)
	case 2, 3:
		end := starts[len(starts)-1] + 1
		for end < len(lines) && (strings.HasPrefix(lines[end], "  ") || lines[end] == "" && end+1 < len(lines) && strings.HasPrefix(lines[end+1], "  ")) {
			end++
		}
		added = append(make([]string, len(gap)-1), strings.Split(g.item(marker+" "), "\n")...)
		lines = slices.Insert(lines, end, added...)
	case 4, 5:
		end := len(lines) - 1
		if at+1 < len(starts) {
			end = starts[at+1]
		}
		lines = slices.Delete(lines, starts[at], end)
	default:
		return g.change(text)
	}
	if g.IntN(4) > 0 {
		number := 0
		for index, line := range lines {
			if digits := len(line) - len(strings.TrimLeft(line, "0123456789")); digits > 0 && strings.HasPrefix(line[digits:], ". ") {
				if number == 0 {
					number, _ = strconv.Atoi(line[:digits])
				}
				lines[index] = strconv.Itoa(number) + line[digits:]
				number++
			}
		}
	}
	return strings.Join(lines, "\n")
}

func TestGeneratedLists(t *testing.T) {
	g := newGenerator(t)
	var codec doctext.Codec = doctext.Go()
	if *engine {
		codec = bunOf(t)
	}
	counts := map[string]int{}
	for pair := *firstPair; pair < *firstPair+uint64(*pairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 8))
		written, gap := g.withList()
		stored, ok := storedOf(written)
		if *engine {
			stored, ok = respelled(t, codec, written)
		}
		if !ok {
			counts["no stored text"]++
			continue
		}
		text := stored.Markdown
		for range 1 + g.IntN(3) {
			text = g.withOtherItems(text, gap)
		}
		kind, problem := compared(t, codec, stored, pmdoc.LineFeeds(text))
		counts[kind]++
		if problem != "" {
			if counts["different"]++; counts["different"] <= 6 {
				t.Errorf("pair %d: %s\nstored %q\nnew    %q", pair, problem, stored.Markdown, text)
			}
		}
	}
	t.Logf("%v", counts)
}
