package textparts_test

import (
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

var (
	generatedPairs = flag.Int("pairs", 1500, "how many generated pairs of texts TestPartsReadAsTheWholeText compares")
	firstPair      = flag.Uint64("first-pair", 0, "the number of the first generated pair")
)

type document struct {
	text   string
	blocks []textparts.Block
	nodes  []*pmdoc.Node
	tree   *pmdoc.Node
}

const mintedID = "minted-"

func readTree(markdown string) (*pmdoc.Node, error) {
	minted := 0
	return pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return mintedID + strconv.Itoa(minted)
	})
}

func withoutMintedIDs(nodes []*pmdoc.Node) []*pmdoc.Node {
	for _, node := range nodes {
		pmdoc.Walk(node, func(node *pmdoc.Node) bool {
			if strings.HasPrefix(node.ID(), mintedID) {
				node.Attrs.BlockID = pmdoc.Some(mintedID)
			}
			return true
		})
	}
	return nodes
}

func readDocument(text string) (document, error) {
	_, starts, err := pmdoc.ParseWithSourceStarts(text)
	if err != nil {
		return document{}, err
	}
	tree, err := readTree(text)
	if err != nil {
		return document{}, err
	}
	blocks := make([]textparts.Block, len(starts))
	for index, start := range starts {
		if start < 0 {
			return document{}, errors.New("a block has no place")
		}
		blocks[index].Start = strings.LastIndexByte(text[:start], '\n') + 1
		blocks[index].Kind = tree.Children[index].Type
	}
	for index := range blocks {
		end := len(text)
		if index+1 < len(blocks) {
			end = blocks[index+1].Start
		}
		blocks[index].End = blocks[index].Start + len(strings.TrimRight(text[blocks[index].Start:end], " \t\n"))
	}
	return document{text: text, blocks: blocks, nodes: tree.Children, tree: tree}, nil
}

type comparison struct {
	whole         string
	refused       bool
	needless      bool
	parts         int
	read          int
	difference    string
	wholeDocument *pmdoc.Node
}

func (d document) compare(text string) comparison {
	parts, whole := textparts.Changed(d.text, d.blocks, text)
	result := comparison{whole: whole, parts: len(parts)}
	tree, wholeErr := readTree(text)
	if wholeErr == nil {
		wholeErr = pmdoc.RepeatedBlockID(d.tree, tree, tree)
	}
	result.refused = wholeErr != nil
	if whole != "" {
		return result
	}
	if result.difference = d.misplaced(parts, text); result.difference != "" {
		return result
	}
	var definitions []string
	if wholeErr == nil {
		definitions = pmdoc.FootnoteDefinitionLabels(tree)
		result.wholeDocument = tree
	}
	starts := make(map[int]int, len(d.blocks)+1)
	for index, block := range d.blocks {
		starts[block.Start] = index
	}
	starts[0], starts[len(d.text)] = 0, len(d.blocks)
	var nodes []*pmdoc.Node
	kept := map[int]int{}
	keep := func(from, to int) {
		for block := from; block < to; block++ {
			kept[len(nodes)] = block
			nodes = append(nodes, d.nodes[block])
		}
	}
	next := 0
	for _, part := range parts {
		from, to := starts[part.Stored.Start], starts[part.Stored.End]
		keep(next, from)
		next = to
		read, before, after, err := d.readPart(part, from, to, text, definitions)
		result.read += read
		if err != nil {
			result.needless = wholeErr == nil
			return result
		}
		nodes = append(nodes, before...)
		if after != "" {
			result.difference = after
			return result
		}
	}
	keep(next, len(d.blocks))
	if wholeErr != nil {
		result.difference = fmt.Sprintf("the parts read, and the whole text is refused: %v", wholeErr)
		return result
	}
	if !reflect.DeepEqual(withoutMintedIDs(nodes), withoutMintedIDs(tree.Children)) {
		result.difference = fmt.Sprintf("the parts give\n%s\nand the whole text\n%s", rendered(nodes), rendered(tree.Children))
		return result
	}
	result.difference = d.rewritten(tree, kept)
	return result
}

func (d document) readPart(part textparts.Part, from, to int, text string, definitions []string) (read int, nodes []*pmdoc.Node, difference string, err error) {
	piece := text[part.New.Start:part.New.End]
	before, after := 0, 0
	if to < len(d.blocks) {
		end := len(d.text)
		if to+1 < len(d.blocks) {
			end = d.blocks[to+1].Start
		}
		piece += d.text[part.Stored.End:end]
		after = 1
	}
	if from > 0 {
		start := d.blocks[from-1].Start
		if from == 1 {
			start = 0
		}
		piece = d.text[start:part.Stored.Start] + piece
		before = 1
	}
	read = len(piece)
	lead := 0
	if from > 1 {
		piece, lead = "Before.\n\n"+piece, 1
	}
	stands := definitionsOutside(piece, definitions)
	tree, err := readTree(pmdoc.WithStandInDefinitions(piece, stands))
	if err != nil {
		return read, nil, "", err
	}
	nodes = tree.Children[lead : len(tree.Children)-len(stands)]
	if len(nodes) < before+after {
		return read, nil, fmt.Sprintf("a part with its neighbours reads as %d blocks", len(nodes)), nil
	}
	if before > 0 && !reflect.DeepEqual(withoutMintedIDs(nodes[:1]), withoutMintedIDs(d.nodes[from-1:from])) {
		return read, nil, "the block before a part reads differently: " + rendered(nodes[:1]), nil
	}
	if last := len(nodes) - 1; after > 0 && !reflect.DeepEqual(withoutMintedIDs(nodes[last:]), withoutMintedIDs(d.nodes[to:to+1])) {
		return read, nil, "the block after a part reads differently: " + rendered(nodes[last:]), nil
	}
	return read, nodes[before : len(nodes)-after], "", nil
}

func definitionsOutside(piece string, definitions []string) []string {
	if len(definitions) == 0 {
		return nil
	}
	tree, err := readTree(pmdoc.WithStandInDefinitions(piece, definitions))
	if err != nil {
		return definitions
	}
	inside := map[string]bool{}
	for _, node := range tree.Children[:len(tree.Children)-len(definitions)] {
		for _, label := range pmdoc.FootnoteDefinitionLabels(node) {
			inside[label] = true
		}
	}
	var outside []string
	for _, label := range definitions {
		if !inside[label] {
			outside = append(outside, label)
		}
	}
	return outside
}

func (d document) misplaced(parts []textparts.Part, text string) string {
	borders := map[int]bool{0: true, len(d.text): true}
	for _, block := range d.blocks {
		borders[block.Start] = true
	}
	stored, written := 0, 0
	for index, part := range parts {
		switch {
		case !borders[part.Stored.Start] || !borders[part.Stored.End]:
			return fmt.Sprintf("part %d, %v, does not begin and end at the border of a block", index, part)
		case index > 0 && part.Stored.Start == stored:
			return fmt.Sprintf("part %d, %v, has no block between it and the part before it", index, part)
		case part.Stored.Start < stored || part.New.Start < written || d.text[stored:part.Stored.Start] != text[written:part.New.Start]:
			return fmt.Sprintf("the texts differ before part %d, %v", index, part)
		}
		stored, written = part.Stored.End, part.New.End
	}
	if d.text[stored:] != text[written:] {
		return "the texts differ after the last part"
	}
	return ""
}

func (d document) rewritten(tree *pmdoc.Node, kept map[int]int) string {
	if stored, err := pmdoc.Render(d.tree); err != nil || stored != d.text {
		return ""
	}
	text, err := pmdoc.Render(tree)
	if err != nil {
		return ""
	}
	written, err := readDocument(text)
	if err != nil || len(written.blocks) != len(tree.Children) {
		return ""
	}
	for index, block := range kept {
		was := d.text[d.blocks[block].Start:d.blocks[block].End]
		if is := text[written.blocks[index].Start:written.blocks[index].End]; is != was {
			return fmt.Sprintf("the store writes the unchanged block %q as %q", was, is)
		}
	}
	return ""
}

func rendered(nodes []*pmdoc.Node) string {
	text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: nodes})
	if err != nil {
		return err.Error()
	}
	return text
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

func (g *generator) stored() (document, bool) {
	var text strings.Builder
	for range 1 + g.IntN(3) {
		text.WriteString(strings.TrimRight(g.texts[g.IntN(len(g.texts))], "\n") + "\n\n")
		for range g.IntN(3) {
			text.WriteString(g.piece())
		}
	}
	stored := strings.TrimRight(text.String(), "\n") + "\n"
	if g.IntN(4) > 0 {
		tree, err := readTree(stored)
		if err != nil {
			return document{}, false
		}
		if stored, err = pmdoc.Render(tree); err != nil {
			return document{}, false
		}
	}
	d, err := readDocument(stored)
	return d, err == nil && len(d.blocks) > 2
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

func TestPartsReadAsTheWholeText(t *testing.T) {
	t.Parallel()
	g := newGenerator(t)
	counts := map[string]int{}
	for pair := *firstPair; pair < *firstPair+uint64(*generatedPairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 7))
		d, ok := g.stored()
		if !ok {
			counts["no stored text"]++
			continue
		}
		text := g.changed(d.text)
		result := d.compare(text)
		if result.difference != "" {
			t.Errorf("pair %d: %s\nstored %q\nnew    %q", pair, result.difference, d.text, text)
			if counts["different"]++; counts["different"] == 10 {
				t.Fatal("more pairs may differ")
			}
			continue
		}
		verdict := "read"
		if result.refused {
			verdict = "refused"
		}
		switch {
		case result.whole != "":
			counts[verdict+", whole: "+result.whole]++
		case result.needless:
			counts["read, and a part refused"]++
		default:
			counts[verdict+", parts"]++
			counts[fmt.Sprintf("parts %d", min(result.parts, 4))]++
		}
	}
	if counts["read, parts"] < *generatedPairs/4 {
		t.Errorf("only %d of %d pairs are answered by parts: %v", counts["read, parts"], *generatedPairs, counts)
	}
	t.Logf("%v", counts)
}
