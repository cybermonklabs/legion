//go:build testhooks

package pmdoc_test

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const editProject = "EDIT"

type zzOp struct{ Op, Find, With, After, Markdown string }

const (
	editTimeShapesEnv     = "EDIT_TIME_SHAPES"
	editTimeOperationsEnv = "EDIT_TIME_OPERATIONS"
	editTimeRunsEnv       = "EDIT_TIME_RUNS"
	editTimeProfileEnv    = "EDIT_TIME_PROFILE"
	editTimeStatesEnv     = "EDIT_TIME_STATES"
)

const (
	editChange          = "change"
	editChangeUnguarded = "change-unguarded"
	editRow             = "row"
	editParagraph       = "paragraph"
	editTwo             = "two"
	editList            = "list"
	editListBeside      = "list-beside"
	editOften           = "often"
	editFresh           = "fresh"
)

const (
	situationNone  = "none"
	situationPage  = "page"
	situationWrite = "write"
)

const (
	editsInACell       = 5
	editPlacesWanted   = 2*editsInACell + 2
	grownStateBytes    = 8_200_000
	oftenRewrites      = 1000
	oftenLine          = "Status after pass"
	measuredDocument   = "measured.md"
	warmUpDocument     = "warm-up.md"
	warmUpPhrase       = "The first place"
	editedTableBytes   = pmdoc.MaxDocumentBytes - 24<<10
	editedRowBytes     = 1500
	editedBlockCount   = 3000
	editedBlockBytes   = 340
	editedProseBytes   = 8 * pmdoc.MaxDocumentBytes / 10
	editedPassageBytes = 700
	linkedIssues       = 20
	holdGoal           = 1.0
	requestGoal        = 1.8
)

var editVocabulary = strings.Fields(`the server reads each stored block and writes one change with its version while the
	page keeps its own copy of the text so that a reader sees what an agent wrote and when it was written a list a table
	and a paragraph stand beside each other in most documents here and every row names the issue that it belongs to`)

func editWords(seed, size int) string {
	var words strings.Builder
	for step := seed; words.Len() < size; step++ {
		if words.Len() > 0 {
			words.WriteByte(' ')
		}
		words.WriteString(editVocabulary[(step*31+step*step*7+seed)%len(editVocabulary)])
	}
	return words.String()
}

func linkedIssue(n int) string { return fmt.Sprintf("%s-%d", editProject, 1+n%linkedIssues) }

func editedTableRow(name string, n int) string {
	return fmt.Sprintf("| %s %05d | %s | open | The notes of %s %05d say that %s |",
		name, n, linkedIssue(n), strings.ToLower(name), n, editWords(n, editedRowBytes-80))
}

func editedTable() string {
	var table strings.Builder
	table.WriteString("# Measured work\n\n| Entry | Issue | State | Notes |\n| --- | --- | --- | --- |\n")
	for row := 1; table.Len() < editedTableBytes-editedRowBytes; row++ {
		table.WriteString(editedTableRow("Entry", row) + "\n")
	}
	return table.String()
}

func editedBlock(n, size int) string {
	switch n % 10 {
	case 0:
		return fmt.Sprintf("## Section %05d", n)
	case 3, 7:
		items := make([]string, 0, 3)
		for item := range 3 {
			items = append(items, fmt.Sprintf("- Point %05d %d of %s says that %s", n, item, linkedIssue(n+item), editWords(n+item, size/3-40)))
		}
		return strings.Join(items, "\n")
	default:
		return fmt.Sprintf("Paragraph %05d of %s says that %s.", n, linkedIssue(n), editWords(n, size-40))
	}
}

func editedBlocks() string {
	blocks := make([]string, 0, editedBlockCount)
	for n := range editedBlockCount {
		blocks = append(blocks, editedBlock(n, editedBlockBytes))
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func oftenEditedBlocks() string {
	blocks := strings.Split(strings.TrimSuffix(editedBlocks(), "\n"), "\n\n")
	blocks[len(blocks)/2+1] = fmt.Sprintf("%s %04d the work goes on.", oftenLine, 0)
	return strings.Join(blocks, "\n\n") + "\n"
}

func editedProse() string {
	var prose strings.Builder
	for n := 0; prose.Len() < editedProseBytes; n++ {
		prose.WriteString(editedBlock(n, editedPassageBytes) + "\n\n")
	}
	return strings.TrimSuffix(prose.String(), "\n")
}

type editShape struct {
	name     string
	archived bool
	markdown func(t *testing.T) string
	stored   func(t *testing.T, uploaded []byte) []byte
}

func (s editShape) lacks(t *testing.T, format string, args ...any) {
	t.Helper()
	if s.archived {
		t.Skipf(format, args...)
	}
	t.Fatalf(format, args...)
}

func builtInShapes() map[string]editShape {
	text := func(markdown func() string) func(*testing.T) string {
		return func(*testing.T) string { return markdown() }
	}
	grown := func(t *testing.T, uploaded []byte) []byte {
		t.Helper()
		return grownState(t, uploaded, grownStateBytes)
	}
	return map[string]editShape{
		"table":  {name: "table", markdown: text(editedTable), stored: grown},
		"blocks": {name: "blocks", markdown: text(editedBlocks), stored: grown},
		"prose":  {name: "prose", markdown: text(editedProse), stored: grown},
	}
}

func oftenShape() editShape {
	return editShape{
		name: "blocks-often", markdown: func(*testing.T) string { return oftenEditedBlocks() },
		stored: func(t *testing.T, uploaded []byte) []byte {
			t.Helper()
			return grownState(t, rewrittenState(t, uploaded), grownStateBytes)
		},
	}
}

func storedShapes(t *testing.T, name, directory string) []editShape {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(directory, "*.bin"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("the shape %s holds no stored state (%v), want <document>.<n>.bin files", name, err)
	}
	rows := make(map[string][]string)
	for _, path := range paths {
		document, number, found := strings.Cut(strings.TrimSuffix(filepath.Base(path), ".bin"), ".")
		if _, err := strconv.Atoi(number); !found || err != nil {
			t.Fatalf("the shape %s holds a file that is not named <document>.<n>.bin", name)
		}
		rows[document] = append(rows[document], path)
	}
	var shapes []editShape
	for ordinal, document := range slices.Sorted(maps.Keys(rows)) {
		files := rows[document]
		slices.SortFunc(files, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) })
		folded := func(t *testing.T) *crdt.Doc {
			t.Helper()
			doc := crdt.New(crdt.WithFormatCleanup(false))
			for _, file := range files {
				row, err := os.ReadFile(file) //nolint:gosec // G304: a file of the directory that the caller names.
				if err != nil {
					t.Fatalf("read a stored row: %v", err)
				}
				applyState(t, doc, row)
			}
			return doc
		}
		shapes = append(shapes, editShape{
			name: fmt.Sprintf("%s-%d", name, ordinal+1), archived: true,
			markdown: func(t *testing.T) string {
				t.Helper()
				return markdownOf(t, treeOf(t, folded(t)))
			},
			stored: func(t *testing.T, _ []byte) []byte {
				t.Helper()
				return crdt.EncodeStateAsUpdateV1(folded(t), nil)
			},
		})
	}
	return shapes
}

func markdownOf(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render a stored document: %v", err)
	}
	return markdown
}

type wordGap struct {
	text  int
	index int
}

func textsOf(fragment *crdt.YXmlFragment) []*crdt.YXmlText {
	var texts []*crdt.YXmlText
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		switch node := child.(type) {
		case *crdt.YXmlText:
			texts = append(texts, node)
		case *crdt.YXmlElement:
			texts = append(texts, textsOf(&node.YXmlFragment)...)
		}
		return true
	})
	return texts
}

func grownState(t *testing.T, state []byte, size int) []byte {
	t.Helper()
	const wordsOfAClient = 3600
	const word = "a-word-that-does-not-stay "
	doc := decodedState(t, state)
	want := markdownOf(t, treeOf(t, doc))
	var gaps []wordGap
	for number, text := range textsOf(doc.GetXmlFragment("prosemirror")) {
		content := text.ToString()
		for index := range len(content) {
			if content[index] == ' ' {
				gaps = append(gaps, wordGap{text: number, index: index + 1})
			}
		}
	}
	shuffle := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same history in each run, and no secret.
	shuffle.Shuffle(len(gaps), func(i, j int) { gaps[i], gaps[j] = gaps[j], gaps[i] })
	grown, next := state, 0
	for client := crdt.ClientID(1_000_001); len(grown) < size; client++ {
		doc = doc.Clone(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		texts := textsOf(doc.GetXmlFragment("prosemirror"))
		words := min(wordsOfAClient, max(100, (size-len(grown))/16))
		doc.Transact(func(transaction *crdt.Transaction) {
			for range words {
				gap := gaps[next%len(gaps)]
				next++
				texts[gap.text].Insert(transaction, gap.index, word, nil)
				texts[gap.text].Delete(transaction, gap.index, len(word))
			}
		})
		grown = crdt.EncodeStateAsUpdateV1(doc, nil)
	}
	read := decodedState(t, grown)
	if got := markdownOf(t, treeOf(t, read)); got != want {
		t.Fatalf("the document reads otherwise after its history grew: %d bytes of Markdown, want the same %d", len(got), len(want))
	}
	var clocks uint64
	for _, clock := range read.StateVector() {
		clocks += clock
	}
	if structs := read.StructCount(); structs >= (1<<20) || clocks <= uint64((1<<20)) {
		t.Fatalf("the history holds %d items and %d characters, want fewer items than %d and more characters", structs, clocks, (1 << 20))
	}
	return grown
}

func rewrittenState(t *testing.T, state []byte) []byte {
	t.Helper()
	doc := decodedState(t, state)
	tree := treeOf(t, doc)
	at := slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool {
		return strings.HasPrefix(pmdoc.TextContent(block), oftenLine)
	})
	if at < 0 {
		t.Fatal("the document has no line that is written often")
	}
	for pass := 1; pass <= oftenRewrites; pass++ {
		doc = doc.Clone(crdt.WithClientID(crdt.ClientID(2_000_000+pass)), crdt.WithFormatCleanup(false))
		line := *tree.Children[at]
		text := *line.Children[0]
		text.Text = fmt.Sprintf("%s %04d the work goes on.", oftenLine, pass)
		line.Children = []*pmdoc.Node{&text}
		next := *tree
		next.Children = slices.Clone(tree.Children)
		next.Children[at] = &line
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(transaction *crdt.Transaction) error {
			return pmdoc.Update(transaction, fragment, &next)
		}); err != nil {
			t.Fatalf("rewrite the line for the %dth time: %v", pass, err)
		}
		tree = &next
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

type editPlace struct{ block, phrase, text string }

type editPlaces struct {
	table                string
	columns              int
	change, own, inAList []editPlace
}

var plainText = regexp.MustCompile(`^[A-Za-z0-9 ,.-]+$`)

func plainTextOf(block *pmdoc.Node) string {
	var text strings.Builder
	for _, child := range block.Children {
		if child.Type != "text" || len(child.Marks) > 0 {
			return ""
		}
		text.WriteString(child.Text)
	}
	if !plainText.MatchString(text.String()) {
		return ""
	}
	return text.String()
}

func uniquePhrase(markdown, text string) string {
	const words = 6
	fields := strings.Fields(text)
	for first := 0; first+words <= len(fields); first++ {
		if phrase := strings.Join(fields[first:first+words], " "); strings.Contains(text, phrase) && strings.Count(markdown, phrase) == 1 {
			return phrase
		}
	}
	return ""
}

func fromTheMiddle(blocks []*pmdoc.Node) func(yield func(int, *pmdoc.Node) bool) {
	return func(yield func(int, *pmdoc.Node) bool) {
		for step := range blocks {
			at := (len(blocks)/2 + step) % len(blocks)
			if !yield(at, blocks[at]) {
				return
			}
		}
	}
}

func appendPlace(places []editPlace, wanted int, markdown string, block, paragraph *pmdoc.Node, suits bool) []editPlace {
	if !suits || len(places) == wanted || paragraph.Type != "paragraph" {
		return places
	}
	text := plainTextOf(paragraph)
	phrase := uniquePhrase(markdown, text)
	if phrase == "" {
		return places
	}
	return append(places, editPlace{block: block.ID(), phrase: phrase, text: text})
}

func placesOf(t *testing.T, state []byte) editPlaces {
	t.Helper()
	tree := treeOf(t, decodedState(t, state))
	markdown := markdownOf(t, tree)
	for _, block := range tree.Children {
		if block.Type == "table" && len(pmdoc.TextContent(block)) > len(markdown)/2 {
			return rowPlaces(t, markdown, block)
		}
	}
	var places editPlaces
	isList := func(at int) bool {
		return at >= 0 && at < len(tree.Children) && strings.HasSuffix(tree.Children[at].Type, "_list")
	}
	for at, block := range fromTheMiddle(tree.Children) {
		places.change = appendPlace(places.change, editPlacesWanted, markdown, block, block, !isList(at-1) && !isList(at+1))
		if isList(at) && len(block.Children[0].Children) == 1 {
			places.inAList = appendPlace(places.inAList, editsInACell, markdown, block, block.Children[0].Children[0], true)
		}
	}
	places.own = places.change[:min(editsInACell, len(places.change))]
	return places
}

func rowPlaces(t *testing.T, markdown string, table *pmdoc.Node) editPlaces {
	t.Helper()
	places := editPlaces{table: table.ID(), columns: len(table.Children[0].Children)}
	for _, row := range fromTheMiddle(table.Children[1:]) {
		longest := ""
		for _, cell := range row.Children {
			pmdoc.Walk(cell, func(node *pmdoc.Node) bool {
				if text := plainTextOf(node); node.Type == "paragraph" && len(text) > len(longest) {
					longest = text
				}
				return true
			})
		}
		if phrase := uniquePhrase(markdown, longest); phrase != "" {
			places.change = append(places.change, editPlace{block: table.ID(), phrase: phrase})
		}
		if len(places.change) == editPlacesWanted {
			break
		}
	}
	return places
}

func partsOf(text string, count int) []string {
	words := strings.Fields(text)
	parts := make([]string, count)
	for part := range parts {
		parts[part] = strings.Join(words[part*len(words)/count:(part+1)*len(words)/count], " ")
	}
	return parts
}

func (p editPlaces) operation(operation string, number int) (op zzOp, block string, ok bool) {
	places, ofATable := p.change, p.table != ""
	switch operation {
	case editRow:
		if !ofATable {
			places = nil
		}
	case editParagraph:
		if ofATable {
			places = nil
		}
	case editTwo, editList:
		places = p.own
	case editListBeside:
		places = p.inAList
	}
	if number > len(places) {
		return zzOp{}, "", false
	}
	place := places[number-1]
	halves, thirds := partsOf(place.text, 2), partsOf(place.text, 3)
	switch operation {
	case editChange, editChangeUnguarded:
		op = zzOp{Op: "replace", Find: place.phrase, With: place.phrase + " again"}
	case editRow:
		cells := slices.Repeat([]string{"open"}, p.columns)
		cells[0] = fmt.Sprintf("Added %05d", number)
		cells[p.columns-1] = fmt.Sprintf("A row for %s says that %s", linkedIssue(number), editWords(number, editedRowBytes-80))
		op = zzOp{Op: "insert", After: place.phrase, Markdown: "| " + strings.Join(cells, " | ") + " |"}
	case editParagraph:
		op = zzOp{
			Op: "insert", After: "block:" + place.block,
			Markdown: fmt.Sprintf("An added paragraph for %s says that %s.\n", linkedIssue(number), editWords(number, editedBlockBytes-60)),
		}
	case editTwo:
		op = zzOp{Op: "replace", Find: place.text, With: halves[0] + "\n\nThen " + halves[1]}
	case editList:
		op = zzOp{Op: "replace", Find: place.text, With: "- " + halves[0] + "\n- Then " + halves[1]}
	case editListBeside:
		op = zzOp{Op: "replace", Find: place.text, With: thirds[0] + "\n\nThen " + thirds[1] + "\n\n- Then " + thirds[2]}
	}
	return op, place.block, true
}

func (p editPlaces) between(number int) zzOp {
	place := p.change[len(p.change)-number]
	return zzOp{Op: "replace", Find: place.phrase, With: place.phrase + " meanwhile"}
}

func applyState(t *testing.T, doc *crdt.Doc, state []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode a stored state: %v", err)
	}
}

func decodedState(t *testing.T, state []byte) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithFormatCleanup(false))
	applyState(t, doc, state)
	return doc
}

func treeOf(t *testing.T, doc *crdt.Doc) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ReadForRendering(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read a stored document: %v", err)
	}
	return tree
}

func TestZZParts(t *testing.T) {
	for _, name := range strings.Split(os.Getenv("ZZ"), ",") {
		shape, ok := builtInShapes()[name]
		if name == "often" {
			shape, ok = oftenShape(), true
		}
		if !ok {
			t.Skip(name)
		}
		markdown := shape.markdown(t)
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		rendered := markdownOf(t, tree)
		doc := crdt.New(crdt.WithClientID(5))
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatal(err)
		}
		uploaded := crdt.EncodeStateAsUpdateV1(doc, nil)
		fmt.Printf("ZZ %s markdown=%d rendered=%d same=%v blocks=%d uploaded=%d\n", name, len(markdown), len(rendered), markdown == rendered, len(tree.Children), len(uploaded))
		start := time.Now()
		state := shape.stored(t, uploaded)
		took := time.Since(start)
		start = time.Now()
		read := decodedState(t, state)
		decode := time.Since(start)
		var clocks uint64
		for _, c := range read.StateVector() {
			clocks += c
		}
		fmt.Printf("ZZ %s state=%d clients=%d structs=%d clocks=%d grow=%v decode=%v\n", name, len(state), len(read.StateVector()), read.StructCount(), clocks, took, decode)
		places := placesOf(t, state)
		fmt.Printf("ZZ %s change=%d own=%d beside=%d table=%v columns=%d\n", name, len(places.change), len(places.own), len(places.inAList), places.table != "", places.columns)
		for _, operation := range []string{editChange, editRow, editParagraph, editTwo, editList, editListBeside} {
			op, block, ok := places.operation(operation, 5)
			fmt.Printf("ZZ %s %s ok=%v block=%v %.90q %.120q %.60q\n", name, operation, ok, block != "", op.Find+op.After, op.With, op.Markdown)
		}
	}
}

func TestZZSettles(t *testing.T) {
	parse := func(markdown string) *pmdoc.Node {
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		return tree
	}
	show := func(what string, before, after *pmdoc.Node, first, last int) {
		reads := 0
		stop := pmdoc.CountReadBacksForTest(func(int) { reads++ })
		agreed := pmdoc.AgreeWithReadBack(before, after, first, last, true)
		stop()
		was, now := markdownOf(t, after), markdownOf(t, agreed)
		fmt.Printf("ZZ settles %q changed=%v reads=%d was=%q now=%q\n", what, was != now, reads, was, now)
	}
	for _, c := range [][3]string{
		{"- kept\n- too", "One.\n\nTwo.", "0"},
		{"- kept\n- too", "One.\n\nTwo.\n\n- three", "0"},
		{"- kept\n- too", "One.\n\n- three\n- four", "0"},
		{"- kept\n- too", "One.\n\n- three\n- four", "1"},
		{"- kept\n\n- too", "One.\n\nTwo.\n\n- three", "0"},
	} {
		before := parse("Lead.\n\n" + c[0] + "\n\nEnd.\n")
		at := int(c[2][0] - '0')
		list := *before.Children[1]
		list.Children = slices.Clone(list.Children)
		item := *list.Children[at]
		item.Children = parse(c[1] + "\n").Children
		list.Children[at] = &item
		after := *before
		after.Children = slices.Clone(before.Children)
		after.Children[1] = &list
		show(fmt.Sprintf("inner %q", c), before, &after, 1, 1)
	}
	for _, beside := range []string{"- a\n- b\n\nHere.\n\nEnd.\n", "Lead.\n\nHere.\n\n- a\n- b\n"} {
		before := parse(beside)
		at := slices.IndexFunc(before.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "Here." })
		after := *before
		after.Children = slices.Clone(before.Children)
		after.Children[at] = parse("- one\n- two\n").Children[0]
		show("top "+beside, before, &after, at, at)
	}
}
