//go:build !race && testhooks

package documents_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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
	situationNone   = "none"
	situationPage   = "page"
	situationWrite  = "write"
	situationSilent = "silent"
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
	editedBlockBytes   = 382
	editedProseBytes   = 8 * pmdoc.MaxDocumentBytes / 10
	editedPassageBytes = 700
	linkedIssues       = 20
	holdGoal           = 1.0
	requestGoal        = 1.8
	silentHoldGoal     = holdGoal + 0.5
	silentRequestGoal  = requestGoal + 1.5
	repeats            = 4
	editsBeforeACell   = 6
	bareShapeSuffix    = "-no-statistics"
	specShapeSuffix    = "-spec"
	repeatNeeds        = 5 * time.Minute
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
	bare     bool
	spec     bool
	markdown func(t *testing.T) string
	stored   func(t *testing.T, uploaded []byte) []byte
	splice   spliceOutcome
}

type spliceOutcome int

const (
	spliceUnjudged spliceOutcome = iota
	splices
	declines
)

func requireSplice(t *testing.T, shape editShape, edit timedEdit) {
	t.Helper()
	const wholeDocument = 500_000
	renders := 0
	for _, work := range edit.work {
		if work.kind == workRender && work.phase == underTheLock && work.bytes >= wholeDocument {
			renders++
		}
	}
	fmt.Printf("SPLICE shape=%s whole-renders-under-the-lock=%d\n", shape.name, renders)
	if shape.splice != spliceUnjudged && (shape.splice == declines) != (renders > 0) {
		t.Errorf("the edit of the shape %s rendered the whole document %d times under the lock, which is not what its splice does", shape.name, renders)
	}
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
	shapes := map[string]editShape{
		"table":  {name: "table", markdown: text(editedTable), stored: grown},
		"blocks": {name: "blocks", markdown: text(editedBlocks), stored: grown, splice: splices},
		"prose":  {name: "prose", markdown: text(editedProse), stored: grown},
		"blocks-rule-first": {
			name: "blocks-rule-first", stored: grown, splice: declines,
			markdown: text(func() string { return "***\n\n" + editedBlocks() }),
		},
		"blocks-forced-as-it-stands": {
			name: "blocks-forced-as-it-stands", markdown: text(editedBlocks), splice: declines,
			stored: func(t *testing.T, uploaded []byte) []byte {
				t.Helper()
				return withMisreadBlocks(t, grown(t, uploaded), editedBlockCount/2-98, &pmdoc.Node{
					Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(pmdoc.SpliceDeclinedBlockID)},
					Children: []*pmdoc.Node{
						{Type: "text", Text: "The command "},
						{Type: "text", Text: "a\n- one", Marks: []pmdoc.Mark{{Type: "inlineCode"}}},
						{Type: "text", Text: " stands here."},
					},
				})
			},
		},
		"blocks-forced-line-break": {
			name: "blocks-forced-line-break", markdown: text(editedBlocks), splice: declines,
			stored: func(t *testing.T, uploaded []byte) []byte {
				t.Helper()
				return withMisreadBlocks(t, grown(t, uploaded), 0, &pmdoc.Node{Type: "paragraph"}, &pmdoc.Node{
					Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(pmdoc.SpliceDeclinedBlockID)},
					Children: []*pmdoc.Node{{Type: "text", Text: "\n"}},
				})
			},
		},
	}
	for name, shape := range maps.Clone(shapes) {
		shape.name, shape.spec = name+specShapeSuffix, true
		shapes[shape.name] = shape
	}
	for name, shape := range maps.Clone(shapes) {
		shape.name, shape.bare = name+bareShapeSuffix, true
		shapes[shape.name] = shape
	}
	return shapes
}

// withMisreadBlocks puts blocks at a place of the stored document. It fails unless they read back
// as other blocks than they are and each other block of the document reads back as itself.
func withMisreadBlocks(t *testing.T, state []byte, at int, blocks ...*pmdoc.Node) []byte {
	t.Helper()
	doc := decodedState(t, state).Clone(crdt.WithClientID(3_000_001), crdt.WithFormatCleanup(false))
	tree := treeOf(t, doc)
	next := *tree
	next.Children = slices.Insert(slices.Clone(tree.Children), at, blocks...)
	pmdoc.EnsureBlockIDs(&next)
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.Update(transaction, fragment, &next)
	}); err != nil {
		t.Fatalf("write the blocks that read back otherwise: %v", err)
	}
	stored := crdt.EncodeStateAsUpdateV1(doc, nil)
	written := treeOf(t, decodedState(t, stored))
	markdown := markdownOf(t, written)
	if markdown != markdownOf(t, &next) {
		t.Fatal("the stored document is not the one that was written")
	}
	back, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read back the document with the blocks: %v", err)
	}
	alone := func(blocks ...*pmdoc.Node) string { return markdownOf(t, &pmdoc.Node{Type: "doc", Children: blocks}) }
	same := func(a, b *pmdoc.Node) bool { return a.Type == b.Type && alone(a) == alone(b) }
	after := len(tree.Children) - at
	if len(back.Children) < len(tree.Children) || !slices.EqualFunc(back.Children[:at], tree.Children[:at], same) ||
		!slices.EqualFunc(back.Children[len(back.Children)-after:], tree.Children[at:], same) {
		t.Fatalf("a block beside the ones put in reads back otherwise too: %d blocks read back, of %d", len(back.Children), len(written.Children))
	}
	read := back.Children[at : len(back.Children)-after]
	if slices.EqualFunc(read, blocks, same) {
		t.Fatal("the blocks read back as they are, and they must not")
	}
	types := func(nodes []*pmdoc.Node) (names []string) {
		for _, node := range nodes {
			names = append(names, node.Type)
		}
		return names
	}
	fmt.Printf("MISREAD at=%d of=%d written=%q rendered=%q reads-back-as=%q\n", at, len(written.Children), types(blocks), alone(blocks...), types(read))
	return stored
}

func (s editShape) oftenEdited() editShape {
	s.name += "-often"
	s.markdown = func(*testing.T) string { return oftenEditedBlocks() }
	s.stored = func(t *testing.T, uploaded []byte) []byte {
		t.Helper()
		return grownState(t, rewrittenState(t, uploaded), grownStateBytes)
	}
	return s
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
	const clientsBetweenSizes = 8
	const word = "a-word-that-does-not-stay "
	base, all := decodedState(t, state), decodedState(t, state)
	want := markdownOf(t, treeOf(t, base))
	var gaps []wordGap
	for number, text := range textsOf(base.GetXmlFragment("prosemirror")) {
		content := text.ToString()
		for index := range len(content) {
			if content[index] == ' ' {
				gaps = append(gaps, wordGap{text: number, index: index + 1})
			}
		}
	}
	shuffle := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same history in each run, and no secret.
	shuffle.Shuffle(len(gaps), func(i, j int) { gaps[i], gaps[j] = gaps[j], gaps[i] })
	grown, held, next := state, len(state), 0
	for client := crdt.ClientID(1_000_001); held < size; client++ {
		writer := base.Clone(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		texts := textsOf(writer.GetXmlFragment("prosemirror"))
		words := min(wordsOfAClient, max(100, (size-held)/16))
		writer.Transact(func(transaction *crdt.Transaction) {
			for range words {
				gap := gaps[next%len(gaps)]
				next++
				texts[gap.text].Insert(transaction, gap.index, word, nil)
				texts[gap.text].Delete(transaction, gap.index, len(word))
			}
		})
		update := crdt.EncodeStateAsUpdateV1(writer, base.StateVector())
		applyState(t, all, update)
		if held += len(update); held >= size || client%clientsBetweenSizes == 0 {
			grown = crdt.EncodeStateAsUpdateV1(all, nil)
			held = len(grown)
		}
	}
	read := decodedState(t, grown)
	if got := markdownOf(t, treeOf(t, read)); got != want {
		t.Fatalf("the document reads otherwise after its history grew: %d bytes of Markdown, want the same %d", len(got), len(want))
	}
	var clocks uint64
	for _, clock := range read.StateVector() {
		clocks += clock
	}
	if structs := read.StructCount(); structs >= docs.MaxUpdateItems() || clocks <= uint64(docs.MaxUpdateItems()) {
		t.Fatalf("the history holds %d items and %d characters, want fewer items than %d and more characters", structs, clocks, docs.MaxUpdateItems())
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

type editPlace struct{ block, unlistedToken, phrase, text string }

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

func appendPlace(places []editPlace, wanted int, markdown string, paragraph *pmdoc.Node, suits bool) []editPlace {
	if !suits || len(places) == wanted || paragraph.Type != "paragraph" {
		return places
	}
	text := plainTextOf(paragraph)
	phrase := uniquePhrase(markdown, text)
	if phrase == "" {
		return places
	}
	return append(places, editPlace{block: paragraph.ID(), phrase: phrase, text: text})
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
		places.change = appendPlace(places.change, editPlacesWanted, markdown, block, !isList(at-1) && !isList(at+1))
		if isList(at) && len(block.Children[0].Children) == 1 {
			places.inAList = appendPlace(places.inAList, editsInACell, markdown, block.Children[0].Children[0], true)
		}
	}
	places.own = places.change[:min(editsInACell, len(places.change))]
	return places
}

func rowPlaces(t *testing.T, markdown string, table *pmdoc.Node) editPlaces {
	t.Helper()
	places := editPlaces{table: table.ID(), columns: len(table.Children[0].Children)}
	for _, row := range fromTheMiddle(table.Children[1:]) {
		var paragraph *pmdoc.Node
		longest := ""
		for _, cell := range row.Children {
			pmdoc.Walk(cell, func(node *pmdoc.Node) bool {
				if text := plainTextOf(node); node.Type == "paragraph" && len(text) > len(longest) {
					paragraph, longest = node, text
				}
				return true
			})
		}
		if phrase := uniquePhrase(markdown, longest); phrase != "" {
			encoded, err := paragraph.TokenJSON()
			if err != nil {
				t.Fatalf("encode the paragraph of a cell: %v", err)
			}
			token := fmt.Sprintf("sha256:%x", sha256.Sum256(encoded))
			places.change = append(places.change, editPlace{block: paragraph.ID(), unlistedToken: token, phrase: phrase})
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

func (p editPlaces) operation(operation string, number int) (op model.EditOp, place editPlace, ok bool) {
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
		return model.EditOp{}, editPlace{}, false
	}
	place = places[number-1]
	halves, thirds := partsOf(place.text, 2), partsOf(place.text, 3)
	switch operation {
	case editChange, editChangeUnguarded:
		op = model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " again"}
	case editRow:
		cells := slices.Repeat([]string{"open"}, p.columns)
		cells[0] = fmt.Sprintf("Added %05d", number)
		cells[p.columns-1] = fmt.Sprintf("A row for %s says that %s", linkedIssue(number), editWords(number, editedRowBytes-80))
		op = model.EditOp{Op: "insert", After: place.phrase, Markdown: "| " + strings.Join(cells, " | ") + " |"}
	case editParagraph:
		op = model.EditOp{
			Op: "insert", After: "block:" + place.block,
			Markdown: fmt.Sprintf("An added paragraph for %s says that %s.\n", linkedIssue(number), editWords(number, editedBlockBytes-60)),
		}
	case editTwo:
		op = model.EditOp{Op: "replace", Find: place.text, With: halves[0] + "\n\nThen " + halves[1]}
	case editList:
		op = model.EditOp{Op: "replace", Find: place.text, With: "- " + halves[0] + "\n- Then " + halves[1]}
	case editListBeside:
		op = model.EditOp{Op: "replace", Find: place.text, With: thirds[0] + "\n\nThen " + thirds[1] + "\n\n- Then " + thirds[2]}
	}
	return op, place, true
}

func (p editPlaces) between(number int) model.EditOp {
	place := p.change[len(p.change)-number]
	return model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " meanwhile"}
}

func (s *editServer) linkIssues(t *testing.T) {
	t.Helper()
	for n := range linkedIssues {
		s.issue(t, fmt.Sprintf("Linked work %d", n+1), shortSpec)
	}
}

func (s *editServer) uploadWarmUp(t *testing.T) editedDocument {
	t.Helper()
	return s.upload(t, warmUpDocument, "# Warm-up\n\n"+warmUpPhrase+" of a small document.\n\nIts second place.\n")
}

func (s *editServer) uploadMeasured(t *testing.T, shape editShape) editedDocument {
	t.Helper()
	if !shape.spec {
		return s.upload(t, measuredDocument, shape.markdown(t))
	}
	s.issue(t, measuredDocument, shape.markdown(t))
	return s.measured(t, shape)
}

func (s *editServer) measured(t *testing.T, shape editShape) editedDocument {
	t.Helper()
	if !shape.spec {
		return s.named(t, measuredDocument)
	}
	return s.found(t, measuredDocument, `select a.issue_key, a.id from artifacts a join issues i on i.key = a.issue_key where a.is_primary and i.title = $1`)
}

func filledShape(t *testing.T, shape editShape) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "edit time: " + shape.name + os.Getenv("EDIT_TIME_FILLED_KEYS"), Fill: func(_ context.Context, database *store.Store) error {
		start := time.Now()
		server := newEditServer(t, database, nil)
		server.linkIssues(t)
		server.uploadWarmUp(t)
		document := server.uploadMeasured(t, shape)
		server.index(t)
		server.replaceStored(t, document, shape.stored(t, server.stored(t, document)))
		op, _, ok := placesOf(t, server.stored(t, document)).operation(editChange, 1)
		if !ok {
			shape.lacks(t, "the shape %s has no place for the edit that prepares it", shape.name)
		}
		if err := server.send(t, context.Background(), document, []model.EditOp{op}, nil); err != nil {
			t.Fatalf("prepare the shape %s: %v", shape.name, err)
		}
		server.index(t)
		server.replaceStored(t, document, server.stored(t, document))
		tree := treeOf(t, decodedState(t, server.stored(t, document)))
		fmt.Printf("SHAPE shape=%s stored=%d markdown=%d blocks=%d took=%.1fs\n", shape.name, server.storedBytes(t, document),
			len(markdownOf(t, tree)), len(tree.Children), time.Since(start).Seconds())
		server.stop()
		if os.Getenv("EDIT_TIME_FILLED_KEYS") == "" {
			emptyKeyColumns(t, database)
		} else if _, err := database.Pool.Exec(context.Background(), "vacuum (analyze)"); err != nil {
			t.Fatalf("vacuum the shape with filled key columns: %v", err)
		}
		if shape.bare {
			dropStatistics(t, database)
		}
		return nil
	}}
}

type editCell struct{ shape, operation, situation string }

func (c editCell) guarded() bool { return c.operation != editChangeUnguarded }

func (c editCell) String() string {
	guard := "yes"
	if !c.guarded() {
		guard = "no"
	}
	return fmt.Sprintf("shape=%s operation=%s guard=%s situation=%s", c.shape, c.operation, guard, c.situation)
}

func (c editCell) goals() (hold, request float64) {
	if c.situation == situationSilent {
		return silentHoldGoal, silentRequestGoal
	}
	return holdGoal, requestGoal
}

type editTimes struct{ hold, request []time.Duration }

type editTimeMeasure struct {
	operations []string
	profile    string
	runs       int
	controls   map[string]editControl
	cells      []editCell
	times      map[editCell][]editTimes
}

func (m *editTimeMeasure) note(cell editCell, run, number, stored int, edit controlledEdit, more string) {
	var database time.Duration
	for _, statement := range edit.statements {
		if statement.own && statement.phase == underTheLock {
			database += statement.took
		}
	}
	counts := "no"
	if m.controls[cell.shape].counts(edit) {
		counts = "yes"
	}
	fmt.Printf("EDIT %s run=%d edit=%d stored=%d hold=%.3f database=%.3f request=%.3f logged=%d on-its-connection=%d control=%.4f,%.4f counts=%s%s\n",
		cell, run, number, stored, edit.hold.Seconds(), database.Seconds(), edit.request.Seconds(), edit.logged, edit.onItsConnection, edit.before.Seconds(), edit.after.Seconds(), counts, more)
	if _, known := m.times[cell]; !known {
		m.cells = append(m.cells, cell)
		m.times[cell] = nil
	}
	for len(m.times[cell]) < number {
		m.times[cell] = append(m.times[cell], editTimes{})
	}
	times := &m.times[cell][number-1]
	if !m.controls[cell.shape].counts(edit) || len(times.hold) == m.runs {
		return
	}
	times.hold, times.request = append(times.hold, edit.hold), append(times.request, edit.request)
}

func (m *editTimeMeasure) wants(t *testing.T, cell editCell, run int) bool {
	t.Helper()
	if run <= m.runs {
		return true
	}
	deadline, bounded := t.Deadline()
	return (!bounded || time.Until(deadline) > repeatNeeds) &&
		slices.ContainsFunc(m.times[cell], func(times editTimes) bool { return len(times.hold) < m.runs })
}

func medianSeconds(times []time.Duration) float64 {
	sorted := slices.Sorted(slices.Values(times))
	middle := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[middle-1] + sorted[middle]).Seconds() / 2
	}
	return sorted[middle].Seconds()
}

func (m *editTimeMeasure) printMedians() (missed, unjudged int) {
	over := func(seconds, goal float64) string {
		if seconds > goal {
			return "over"
		}
		return "within"
	}
	for _, cell := range m.cells {
		holds, requests := cell.goals()
		for index, times := range m.times[cell] {
			if len(times.hold) < m.runs {
				unjudged++
				fmt.Printf("NOT-JUDGED %s edit=%d runs=%d of %d: the control write was slow in the others\n", cell, index+1, len(times.hold), m.runs)
				continue
			}
			hold, request := medianSeconds(times.hold), medianSeconds(times.request)
			if hold > holds || request > requests {
				missed++
			}
			fmt.Printf("MEDIAN %s edit=%d runs=%d hold=%.3f (%s %.1f) request=%.3f (%s %.1f)\n", cell, index+1, len(times.hold),
				hold, over(hold, holds), holds, request, over(request, requests), requests)
		}
	}
	return missed, unjudged
}

func (m *editTimeMeasure) profiled(t *testing.T, cell editCell, run int, edits func()) {
	t.Helper()
	runtime.GC()
	if m.profile == "" {
		edits()
		return
	}
	file, err := os.Create(filepath.Join(m.profile, fmt.Sprintf("cpu-%s-%s-%s-%d.pb.gz", cell.shape, cell.operation, cell.situation, run)))
	if err != nil {
		t.Fatalf("create the profile: %v", err)
	}
	defer file.Close()
	if err := pprof.StartCPUProfile(file); err != nil {
		t.Fatalf("start the profile: %v", err)
	}
	defer pprof.StopCPUProfile()
	edits()
}

func warmUp(t *testing.T, rig *editRig, document editedDocument) timedEdit {
	t.Helper()
	return rig.edit(t, document, editRequest{
		ops:   []model.EditOp{{Op: "replace", Find: warmUpPhrase, With: warmUpPhrase + " again"}},
		guard: rig.guard(t, document, editPlace{block: rig.blockWith(t, document, warmUpPhrase)}),
	})
}

func (r *editRig) reuseItsPlans(t *testing.T, document editedDocument, places editPlaces) {
	t.Helper()
	place := places.change[len(places.change)-1]
	changed := place.phrase + " again"
	for number := range editsBeforeACell {
		op := model.EditOp{Op: "replace", Find: place.phrase, With: changed}
		if number%2 == 1 {
			op.Find, op.With = changed, place.phrase
		}
		r.edit(t, document, editRequest{ops: []model.EditOp{op}})
	}
}

func (m *editTimeMeasure) edits(t *testing.T, cell editCell, shape editShape, run int) {
	t.Helper()
	var customize []func(*testserver.TestServerOptions)
	var owner *silentOwner
	if cell.situation == situationSilent {
		owner = newSilentOwner()
		customize = append(customize, owner.joins)
	}
	rig := newEditRig(t, storetest.OpenFilled(t, filledShape(t, shape)), customize...)
	loadsFirst := warmUp(t, rig, rig.named(t, warmUpDocument)).loadedBeforeTheLock()
	document := rig.measured(t, shape)
	places := placesOf(t, rig.stored(t, document))
	if cell.situation == situationWrite && len(places.change) < editPlacesWanted {
		shape.lacks(t, "the document has %d places, want %d for the edits and the writes in between", len(places.change), editPlacesWanted)
	}
	if cell.situation == situationPage {
		defer rig.openPage(t, document)()
	}
	if owner != nil {
		owner.owns(t, rig.database, document)
	}
	rig.reuseItsPlans(t, document, places)
	last := editsInACell
	if cell.operation == editOften {
		last = 1
	}
	control := m.controls[cell.shape].session(t, rig.database)
	m.profiled(t, cell, run, func() {
		for number := 1; number <= last; number++ {
			op, place, ok := places.operation(cell.operation, number)
			if cell.operation == editOften {
				op, place, ok = oftenOperation(t, rig, document)
			}
			if !ok {
				shape.lacks(t, "the document has no place number %d for the operation %s", number, cell.operation)
			}
			edit := editRequest{ops: []model.EditOp{op}}
			if cell.guarded() {
				edit.guard = rig.guard(t, document, place)
			}
			more := ""
			if cell.situation == situationWrite {
				write := rig.writes(t, document, places.between(number))
				if loadsFirst {
					edit.between, more = write, " write=between-the-load-and-the-lock"
				} else {
					edit.before, more = write, " write=before-the-first-begin"
				}
			}
			stored, asked := rig.storedBytes(t, document), int64(0)
			if owner != nil {
				asked = owner.asked.Load()
			}
			timed := control.edit(t, rig, document, edit)
			m.note(cell, run, number, stored, timed, more)
			requireSplice(t, shape, timed.timedEdit)
			if owner == nil {
				continue
			}
			if times := owner.asked.Load() - asked; times != 1 {
				t.Errorf("edit %d asked the silent owner %d times, want once", number, times)
			}
		}
	})
}

func oftenOperation(t *testing.T, rig *editRig, document editedDocument) (op model.EditOp, place editPlace, ok bool) {
	t.Helper()
	for _, node := range treeOf(t, decodedState(t, rig.stored(t, document))).Children {
		if text := pmdoc.TextContent(node); strings.HasPrefix(text, oftenLine) {
			next := fmt.Sprintf("%s %04d the work goes on.", oftenLine, oftenRewrites+1)
			return model.EditOp{Op: "replace", Find: text, With: next}, editPlace{block: node.ID()}, true
		}
	}
	return model.EditOp{}, editPlace{}, false
}

var indexStatement = regexp.MustCompile(
	`(?i)\b(?:insert into|update|delete from)\s+(?:document_block(?:s|_texts|_versions)|document_indexed_versions|block_refs|graph_nodes|graph_tuples)\b`)

func (m *editTimeMeasure) freshEdit(t *testing.T, cell editCell, shape editShape, run int) {
	t.Helper()
	rig := newEditRig(t, storetest.Open(t))
	rig.linkIssues(t)
	small := rig.uploadWarmUp(t)
	rig.index(t)
	warmUp(t, rig, small)
	control := m.controls[cell.shape].session(t, rig.database)
	document := rig.uploadMeasured(t, shape)
	op, place, ok := placesOf(t, rig.stored(t, document)).operation(editChange, 1)
	if !ok {
		t.Fatal("the uploaded document has no place to change")
	}
	edit := editRequest{ops: []model.EditOp{op}, guard: rig.guard(t, document, place)}
	stored := rig.storedBytes(t, document)
	if !rig.indexOwed(t, document) {
		t.Fatal("the block index of the uploaded document is not owed any more when the edit starts")
	}
	m.profiled(t, cell, run, func() {
		timed := control.edit(t, rig, document, edit)
		var index time.Duration
		for _, statement := range timed.statements {
			if statement.own && indexStatement.MatchString(statement.sql) {
				index += statement.took
			}
		}
		m.note(cell, run, 1, stored, timed, fmt.Sprintf(" index=%.3f", index.Seconds()))
	})
}

func (m *editTimeMeasure) shapes(t *testing.T) []editShape {
	t.Helper()
	var shapes []editShape
	builtIn := builtInShapes()
	for name := range strings.SplitSeq(os.Getenv(editTimeShapesEnv), ",") {
		if shape, known := builtIn[name]; known {
			shapes = append(shapes, shape)
			continue
		}
		shapes = append(shapes, storedShapes(t, name, filepath.Join(os.Getenv(editTimeStatesEnv), name))...)
	}
	return shapes
}

func (m *editTimeMeasure) run(t *testing.T, shape editShape, run int) {
	t.Helper()
	for _, operation := range m.operations {
		if !timesOperation(operation, shape.name) {
			continue
		}
		cell := editCell{shape: shape.name, operation: operation, situation: situationNone}
		if operation == editFresh {
			if !m.wants(t, cell, run) {
				continue
			}
			t.Run(fmt.Sprintf("%s/%s/%d", shape.name, operation, run), func(t *testing.T) { m.freshEdit(t, cell, shape, run) })
			continue
		}
		measured := shape
		if operation == editOften {
			measured = shape.oftenEdited()
		}
		situations := []string{situationNone, situationPage, situationWrite}
		if operation == editChange {
			situations = append(situations, situationSilent)
		}
		for _, situation := range situations {
			cell.situation = situation
			if !m.wants(t, cell, run) {
				continue
			}
			t.Run(fmt.Sprintf("%s/%s/%s/%d", shape.name, operation, cell.situation, run), func(t *testing.T) { m.edits(t, cell, measured, run) })
		}
	}
}

func timesOperation(operation, shape string) bool {
	shape = strings.TrimSuffix(strings.TrimSuffix(shape, bareShapeSuffix), specShapeSuffix)
	switch operation {
	case editRow:
		return shape != "blocks" && shape != "prose"
	case editParagraph, editTwo, editList, editListBeside:
		return shape != "table"
	case editOften, editFresh:
		return shape == "blocks"
	}
	return true
}

//nolint:paralleltest // it counts the work of the whole process and times it, which a test beside it would change.
func TestEditTimeHold(t *testing.T) {
	if servesEditPage(t) {
		return
	}
	if os.Getenv(editTimeShapesEnv) == "" {
		t.Skipf("%s is not set; packages/envoy/scripts/edit-time.sh sets it", editTimeShapesEnv)
	}
	runs, err := strconv.Atoi(os.Getenv(editTimeRunsEnv))
	if err != nil || runs < 1 {
		t.Fatalf("%s is %q, want a number of runs", editTimeRunsEnv, os.Getenv(editTimeRunsEnv))
	}
	measure := &editTimeMeasure{
		operations: strings.Split(os.Getenv(editTimeOperationsEnv), ","), profile: os.Getenv(editTimeProfileEnv),
		times: make(map[editCell][]editTimes), controls: make(map[string]editControl), runs: runs,
	}
	shapes := measure.shapes(t)
	for _, shape := range shapes {
		if !t.Run(shape.name+"/control", func(t *testing.T) { measure.controls[shape.name] = newEditControl(t, shape) }) {
			return
		}
	}
	shapes = slices.DeleteFunc(shapes, func(shape editShape) bool { return measure.controls[shape.name].limit == 0 })
	for run := 1; run <= runs+repeats; run++ {
		for _, shape := range shapes {
			measure.run(t, shape, run)
		}
	}
	if len(measure.cells) == 0 {
		t.Fatalf("no edit was timed: none of the operations %s is one of the shapes %s", os.Getenv(editTimeOperationsEnv), os.Getenv(editTimeShapesEnv))
	}
	missed, unjudged := measure.printMedians()
	if missed > 0 {
		t.Errorf("%d rows are over a limit; their MEDIAN lines say which one", missed)
	}
	if unjudged > 0 {
		fmt.Printf("ROWS-NOT-JUDGED %d\n", unjudged)
	}
}
