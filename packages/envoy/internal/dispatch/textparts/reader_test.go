package textparts_test

import (
	"errors"
	"flag"
	"fmt"
	"html"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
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
	read := pmdoc.ReadPiece(text, pmdoc.PieceForm{Stored: true, Whole: true})
	if read.Refused != nil {
		return document{}, read.Refused
	}
	starts := read.Starts
	tree, err := readTree(text)
	if err != nil {
		return document{}, err
	}
	if len(starts) != len(tree.Children) {
		return document{}, errors.New("the text has a mark that one reading keeps and the other drops")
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
	whole      string
	refused    bool
	needless   bool
	parts      int
	rows       int
	read       int
	difference string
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
	borders, starts := map[int]bool{len(d.text): true}, map[int]int{}
	for index, block := range d.blocks {
		borders[block.Start], starts[block.Start] = true, index
	}
	borders[0], starts[0], starts[len(d.text)] = true, 0, len(d.blocks)
	if result.difference = misplaced(d.text, text, borders, parts); result.difference != "" {
		return result
	}
	definitions := d.definitions()
	var nodes []*pmdoc.Node
	kept := map[int]int{}
	keep := func(from, to int) {
		for block := from; block < to; block++ {
			kept[len(nodes)] = block
			nodes = append(nodes, d.nodes[block])
		}
	}
	next := 0
	otherwise := ""
	for _, part := range parts {
		from, to := starts[part.Stored.Start], starts[part.Stored.End]
		keep(next, from)
		next = to
		if to == from+1 && d.blocks[from].Kind == "table" {
			stored, written := d.text[part.Stored.Start:part.Stored.End], text[part.New.Start:part.New.End]
			if rows, ok := textparts.Rows(stored, written); ok {
				read, table, difference, err := readRows(stored, written, d.nodes[from], rows, outside(definitions, from, from))
				result.read += read
				result.rows++
				if err != nil {
					result.needless = wholeErr == nil
					return result
				}
				if result.difference = difference; difference != "" {
					return result
				}
				nodes = append(nodes, table)
				continue
			}
		}
		read, before, neighbour, err := d.readPart(part, from, to, text, outside(definitions, from-1, to+1))
		result.read += read
		if err != nil {
			result.needless = wholeErr == nil
			return result
		}
		if neighbour != "" {
			otherwise = neighbour
		}
		nodes = append(nodes, before...)
	}
	keep(next, len(d.blocks))
	if wholeErr != nil {
		if otherwise == "" {
			result.difference = fmt.Sprintf("the parts read, and the whole text is refused: %v", wholeErr)
		}
		return result
	}
	if !reflect.DeepEqual(withoutMintedIDs(nodes), withoutMintedIDs(tree.Children)) {
		result.difference = fmt.Sprintf("%s the parts give\n%s\nand the whole text\n%s", otherwise, rendered(nodes), rendered(tree.Children))
		return result
	}
	result.needless = otherwise != ""
	result.difference = d.rewritten(tree, kept)
	return result
}

func (d document) readPart(part textparts.Part, from, to int, text string, stands string) (read int, nodes []*pmdoc.Node, neighbour string, err error) {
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
	count := strings.Count(stands, standInText)
	if from > 1 {
		piece = stands + "Before.\n\n" + piece
	} else {
		piece += "\n\n" + stands
	}
	tree, err := readTree(piece)
	if err != nil {
		return read, nil, "", err
	}
	nodes = tree.Children
	if from > 1 {
		nodes = nodes[min(count+1, len(nodes)):]
	} else {
		nodes = nodes[:max(len(nodes)-count, 0)]
	}
	if len(nodes) < before+after {
		return read, nil, "", errors.New("a part with its neighbours reads as too few blocks")
	}
	if before > 0 && !reflect.DeepEqual(withoutMintedIDs(nodes[:1]), withoutMintedIDs(d.nodes[from-1:from])) {
		neighbour = fmt.Sprintf("The block before a part reads as %q:", rendered(nodes[:1]))
	}
	if last := len(nodes) - 1; after > 0 && !reflect.DeepEqual(withoutMintedIDs(nodes[last:]), withoutMintedIDs(d.nodes[to:to+1])) {
		neighbour = fmt.Sprintf("The block after a part reads as %q:", rendered(nodes[last:]))
	}
	return read, nodes[before : len(nodes)-after], neighbour, nil
}

func readRows(stored, written string, table *pmdoc.Node, parts []textparts.Part, stands string) (read int, node *pmdoc.Node, difference string, err error) {
	starts, borders := map[int]int{}, map[int]bool{}
	head := 0
	for at, line := 0, 0; at <= len(stored); line++ {
		if line == 2 {
			head = at
		}
		if line >= 2 {
			starts[at], borders[at] = line-1, true
		}
		if at == len(stored) || stored[at] == '\n' {
			break
		}
		at += strings.IndexByte(stored[at:]+"\n", '\n') + 1
	}
	if difference = misplaced(stored, written, borders, parts); difference != "" {
		return 0, nil, difference, nil
	}
	children := table.Children[:1:1]
	next := 1
	for _, part := range parts {
		rows := written[part.New.Start:part.New.End]
		children = append(children, table.Children[next:starts[part.Stored.Start]]...)
		next = starts[part.Stored.End]
		read += head + len(rows)
		tree, err := readTree(stands + "Before.\n\n" + stored[:head] + rows)
		if err != nil {
			return read, nil, "", err
		}
		got := tree.Children[len(tree.Children)-1]
		if len(tree.Children) != 2+strings.Count(stands, standInText) || got.Type != "table" || len(got.Children) != 1+strings.Count(rows, "\n") {
			return read, nil, fmt.Sprintf("the rows %q do not read as one table", rows), nil
		}
		children = append(children, got.Children[1:]...)
	}
	return read, &pmdoc.Node{Type: "table", Attrs: table.Attrs, Children: append(children, table.Children[next:]...)}, "", nil
}

var (
	writtenLabel = regexp.MustCompile(`\[\^((?:\\.|[^\]\\])+)\]:`)
	escapedMark  = regexp.MustCompile(`\\([[:punct:]])`)
)

const standInText = "a definition that stands elsewhere"

type definition struct {
	block int
	text  string
}

func (d document) definitions() []definition {
	var all []definition
	for index, node := range d.nodes {
		for _, label := range pmdoc.FootnoteDefinitionLabels(node) {
			for _, found := range writtenLabel.FindAllStringSubmatch(d.text[d.blocks[index].Start:d.blocks[index].End], -1) {
				if html.UnescapeString(escapedMark.ReplaceAllString(found[1], "$1")) == label {
					all = append(all, definition{index, found[0] + " " + standInText + "\n\n"})
					break
				}
			}
		}
	}
	return all
}

func outside(definitions []definition, from, to int) string {
	var stands strings.Builder
	for _, definition := range definitions {
		if definition.block < from || definition.block >= to {
			stands.WriteString(definition.text)
		}
	}
	return stands.String()
}

func misplaced(stored, text string, borders map[int]bool, parts []textparts.Part) string {
	was, is := 0, 0
	for index, part := range parts {
		switch {
		case !borders[part.Stored.Start] || !borders[part.Stored.End]:
			return fmt.Sprintf("part %d, %v, does not begin and end at a border", index, part)
		case index > 0 && part.Stored.Start == was:
			return fmt.Sprintf("part %d, %v, has nothing between it and the part before it", index, part)
		case part.Stored.Start < was || part.New.Start < is || stored[was:part.Stored.Start] != text[is:part.New.Start]:
			return fmt.Sprintf("the texts differ before part %d, %v", index, part)
		}
		was, is = part.Stored.End, part.New.End
	}
	if stored[was:] != text[is:] {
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

func (g *generator) table() string {
	cells := []string{"1", "text", "*a*", "`b`", "`a\\|b`", "a[^1]", "", "[a](/b)", "<b>", "\\", "- x", "```"}
	table := "| a | b |\n| - | :-: |\n"
	for range 2 + g.IntN(8) {
		table += "| " + cells[g.IntN(len(cells))] + " | " + cells[g.IntN(len(cells))] + " |\n"
	}
	return table + "\n"
}

func (g *generator) stored() (document, bool) {
	var text strings.Builder
	for range 1 + g.IntN(3) {
		text.WriteString(strings.TrimRight(g.texts[g.IntN(len(g.texts))], "\n") + "\n\n")
		for range g.IntN(3) {
			text.WriteString(g.piece())
		}
		if g.IntN(3) == 0 {
			text.WriteString(g.table())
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
	if g.IntN(3) == 0 {
		for from := range len(lines) {
			if row := (at + from) % len(lines); strings.HasPrefix(lines[row], "| ") {
				at = row
				break
			}
		}
	}
	written := writtenLines[g.IntN(len(writtenLines))]
	switch g.IntN(12) {
	case 10:
		lines[at] += lines[at]
	case 11:
		lines[at] = strings.Replace(lines[at], "| ", "| x ", 1)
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

func TestPartsOfAnUploadReadAsTheWholeText(t *testing.T) {
	t.Parallel()
	for _, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			t.Parallel()
			d, err := readDocument(upload.Stored)
			if err != nil {
				t.Fatal(err)
			}
			result := d.compare(pmdoc.LineFeeds(upload.Uploaded))
			if result.difference != "" {
				t.Error(result.difference)
			}
			t.Logf("needs %s, parts %d, refused %t, needless %t, whole %q", upload.Needs, result.parts, result.refused, result.needless, result.whole)
		})
	}
}

func TestPartsReadAsTheWholeText(t *testing.T) {
	t.Parallel()
	g := newGenerator(t)
	compared, different := 0, 0
	counts := map[string]int{}
	for pair := *firstPair; pair < *firstPair+uint64(*generatedPairs); pair++ {
		g.Rand = rand.New(rand.NewPCG(pair, 7))
		d, ok := g.stored()
		if !ok {
			continue
		}
		compared++
		text := g.changed(d.text)
		result := d.compare(text)
		if result.difference != "" {
			t.Errorf("pair %d: %s\nstored %q\nnew    %q", pair, result.difference, d.text, text)
			if different++; different == 10 {
				t.Fatalf("10 of %d pairs differ, and more may", compared)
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
			counts["read, and the parts ask for the whole text"]++
		default:
			counts[verdict+", parts"]++
			counts[fmt.Sprintf("parts %d", min(result.parts, 4))]++
			counts["tables read by rows"] += result.rows
		}
	}
	if counts["read, parts"] < compared/3 || counts["tables read by rows"] == 0 {
		t.Errorf("parts answer only %d of %d pairs, and rows %d tables", counts["read, parts"], compared, counts["tables read by rows"])
	}
	t.Logf("%d pairs compared: %v", compared, counts)
}
