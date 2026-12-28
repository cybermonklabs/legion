package pmdoc

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	goast "go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/yuin/goldmark/ast"
)

// editCostShape is one shape of testdata/corpus: its file name, its markdown and its tree as Parse
// reads it.
type editCostShape struct {
	name, markdown string
	tree           *Node
}

// editCostCorpus is every shape of testdata/corpus, parsed. Every one of them parses
// (corpusTrees).
func editCostCorpus(t testing.TB) []editCostShape {
	t.Helper()
	documents := corpusMarkdown(t)
	shapes := make([]editCostShape, 0, len(documents))
	for _, document := range documents {
		tree, err := Parse(document.markdown)
		if err != nil {
			t.Fatalf("parse %s: %v", document.name, err)
		}
		rememberEqualityTree(tree, document.name)
		shapes = append(shapes, editCostShape{name: document.name, markdown: document.markdown, tree: tree})
	}
	return shapes
}

// renderedOrNil is the tree's markdown, or what stands in its place when there is no tree or it
// cannot be rendered: a failure message, never a panic.
func renderedOrNil(tree *Node) string {
	if tree == nil {
		return "<nil>"
	}
	markdown, err := Render(tree)
	if err != nil {
		return fmt.Sprintf("<render: %v>", err)
	}
	return markdown
}

// corpusTrees is every testdata/corpus document parsed and stamped, under the name its failures
// give it (namedTree), since the tests that read it name the blocks by id.
func corpusTrees(t testing.TB) []namedTree {
	t.Helper()
	documents := corpusMarkdown(t)
	trees := make([]namedTree, 0, len(documents))
	for _, document := range documents {
		tree, err := Parse(document.markdown)
		if err != nil {
			t.Fatalf("parse %s: %v", document.name, err)
		}
		EnsureBlockIDs(tree)
		trees = append(trees, namedTree{name: document.name, tree: tree})
	}
	return trees
}

// yjsDocument is a document Update wrote tree into, and its fragment.
func yjsDocument(t testing.TB, tree *Node) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the tree into a Yjs document: %v", err)
	}
	rememberEqualityFragment(fragment, tree)
	return doc, fragment
}

// parsedTree is markdown as Parse reads it, failing t where it does not parse.
func parsedTree(t testing.TB, markdown string) *Node {
	t.Helper()
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree
}

func document(blocks ...*Node) *Node {
	return &Node{Type: "doc", Children: blocks}
}

func textOf(text string, marks ...Mark) *Node {
	return &Node{Type: "text", Text: text, Marks: marks}
}

func paragraphOf(inline ...*Node) *Node {
	return &Node{Type: "paragraph", Children: inline}
}

// readingRefusalFixture is the paragraph that writes markdown as its own block after a blank
// line: the inline html value is written as it stands, so the block's rendering holds it whole.
// job.sh copies this fixture with misreadVerdictRows into its comparison checkout, while
// reading_refusals_test.go also uses it in tests that require the probe's own methods.
func readingRefusalFixture(markdown string) *Node {
	return paragraphOf(textOf("A paragraph whose html writes the fixture."), narrowedHTML("\n\n"+markdown))
}

func headingOf(level int, text string) *Node {
	return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(float64(level))}}, Children: []*Node{textOf(text)}}
}

// frontmatterOf is a front-matter node whose text is text, as the parser stores it, its fences
// included.
func frontmatterOf(text string) *Node {
	return &Node{Type: "frontmatter", Children: []*Node{textOf(text)}}
}

func codeBlockOf(language any, text string) *Node {
	block := &Node{Type: "code_block", Attrs: active.Load().decodeNodeAttrs("code_block", map[string]any{"language": language}, false, false)}
	if text != "" {
		block.Children = []*Node{textOf(text)}
	}
	return block
}

// indexes is 0 to n-1.
func indexes(n int) []int {
	out := make([]int, n)
	for index := range out {
		out[index] = index
	}
	return out
}

// sameTree reports whether two trees are one, block ids included, by readerDump, which prints a
// NaN alike on both sides.
func sameTree(got, want *Node) bool {
	return readerDump(got) == readerDump(want)
}

// TestTheStreamedTokenEqualsTokenJSON holds the streamed document token to "sha256:" and the
// lowercase hex SHA-256 of ValidDocument.TokenJSON(nil) of the document read whole, for every shape
// of the corpus with every block untouched, every block touched, and each block alone touched (as
// read and edited), and each block precondition's token to spanTokens': the span of the last holder
// of the id in pre-order.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheStreamedTokenEqualsTokenJSON(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	token := equalityPrimitive(t, probe, "StreamedToken", wholeStreamedToken)
	blockToken := equalityPrimitive(t, probe, "StreamedBlockToken", wholeStreamedBlockToken)
	// check holds the tokens of the document fragment holds. eachAlone bounds the blocks touched
	// one at a time: every block where it is 0, else the first, the last and every eachAlone-th.
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment, eachAlone int) {
		t.Helper()
		whole, err := ReadUnshared(fragment)
		if err != nil {
			t.Fatalf("%s: read the document whole: %v", name, err)
		}
		tree := whole.Node()
		var spans []TokenSpan
		encoded, err := whole.TokenJSON(&spans)
		if err != nil {
			t.Fatalf("%s: TokenJSON: %v", name, err)
		}
		want := documentToken(encoded)
		if got, err := token(doc, fragment, nil, nil); err != nil || got != want {
			t.Errorf("%s: every block untouched: %q, %v; want %q", name, got, err, want)
		}
		if got, err := token(doc, fragment, indexes(len(tree.Children)), tree.Children); err != nil || got != want {
			t.Errorf("%s: every block touched: %q, %v; want %q", name, got, err, want)
		}
		for index, block := range tree.Children {
			if eachAlone > 0 && index != 0 && index != len(tree.Children)-1 && index%eachAlone != 0 {
				continue
			}
			if got, err := token(doc, fragment, []int{index}, []*Node{block}); err != nil || got != want {
				t.Errorf("%s: block %d alone touched: %q, %v; want %q", name, index, got, err, want)
			}
			changed := edited(block)
			if changed == nil {
				continue
			}
			next, err := ValidateDocument(replaceBlocks(tree, map[int]*Node{index: changed}), "token")
			if err != nil {
				continue
			}
			nextEncoded, err := next.TokenJSON(nil)
			if err != nil {
				t.Fatalf("%s: TokenJSON of block %d edited: %v", name, index, err)
			}
			if got, err := token(doc, fragment, []int{index}, []*Node{changed}); err != nil || got != documentToken(nextEncoded) {
				t.Errorf("%s: block %d alone touched and edited: %q, %v; want %q", name, index, got, err, documentToken(nextEncoded))
			}
		}
		last := map[string]TokenSpan{}
		var ids []string
		for _, span := range spans {
			if _, seen := last[span.ID]; !seen {
				ids = append(ids, span.ID)
			}
			last[span.ID] = span
		}
		for at, id := range ids {
			if eachAlone > 0 && at != 0 && at != len(ids)-1 && at%eachAlone != 0 {
				continue
			}
			span := last[id]
			want := documentToken(encoded[span.Start:span.End])
			if got, found, err := blockToken(doc, fragment, id); err != nil || !found || got != want {
				t.Errorf("%s: block %q's precondition token: %q, found %v, %v; want %q (spanTokens)", name, id, got, found, err, want)
			}
		}
		if got, found, err := blockToken(doc, fragment, "no-block-holds-this-id"); err != nil || found {
			t.Errorf("%s: an id no node carries: %q, found %v, %v; want none", name, got, found, err)
		}
	}

	shapes := 0
	for _, shape := range editCostCorpus(t) {
		doc, fragment := yjsDocument(t, shape.tree)
		check(t, shape.name, doc, fragment, 0)
		shapes++
	}
	t.Logf("shapes: %d", shapes)

	t.Run("a text whose string items end inside a rune", func(t *testing.T) {
		// An item split cuts a surrogate pair, leaving a string item that ends on the first
		// bytes of a rune, which the next item completes. The stream carries those bytes to the
		// next item, so the run hashes as the rune it is and never as the stray bytes of its
		// halves. The items here end on a euro sign's first two bytes and on an emoji's first
		// two and first three, one of them past the end of a piece the stream escapes at a time.
		euro, emoji := "\u20ac", "\U0001F600"
		filler := strings.Repeat("the run goes on ", 300)
		doc := itemsDoc(
			stringItem("Before "),
			stringItem(euro[:2]), stringItem(euro[2:]),
			stringItem(emoji[:2]), stringItem(emoji[2:]),
			stringItem(filler+emoji[:3]), stringItem(emoji[3:]),
			stringItem(" after."),
		)
		check(t, "string items ending inside a rune", doc, doc.GetXmlFragment("prosemirror"), 0)
	})
	t.Run("one short paragraph and an untouched text run of about 1 MiB", func(t *testing.T) {
		long := strings.Repeat("the untouched run goes on ", (1<<20)/len("the untouched run goes on "))
		doc, fragment := yjsDocument(t, document(paragraphOf(textOf("Short.")), paragraphOf(textOf(long))))
		check(t, "long run", doc, fragment, 0)
	})
	for _, elements := range []int{100, 10_000} {
		t.Run(fmt.Sprintf("%d untouched attributed elements", elements), func(t *testing.T) {
			blocks := make([]*Node, elements)
			for index := range blocks {
				blocks[index] = headingOf(1+index%6, fmt.Sprintf("Heading %d", index))
				blocks[index].SetID(fmt.Sprintf("h-%d", index))
			}
			doc, fragment := yjsDocument(t, document(blocks...))
			check(t, fmt.Sprintf("%d headings", elements), doc, fragment, max(1, elements/10))
		})
	}
	t.Run("live values the reader reads as null, and a typed block's written default", func(t *testing.T) {
		cell := func(kind string) *Node {
			return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(1.0), Colwidth: Null[[]float64](), Rowspan: Some(1.0)}}, Children: []*Node{paragraphOf(textOf("c"))}}
		}
		table := &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{cell("table_header")}},
			{Type: "table_row", Children: []*Node{cell("table_cell")}},
		}}
		image := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("i"), Title: Null[string]()}}}
		callout := parsedTree(t, ":::callout{#c1 kind=\"warning\" title=\"T\"}\nBody.\n:::\n").Children[0]
		doc, fragment := yjsDocument(t, document(paragraphOf(textOf("Before.")), table, codeBlockOf(nil, "x := 1"), paragraphOf(image), callout))
		elements := fragment.Children()
		element := func(index int) *crdt.YXmlElement { return elements[index].(*crdt.YXmlElement) }
		tableCell := element(1).Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlElement)
		for _, live := range []struct {
			name    string
			element *crdt.YXmlElement
			key     string
			want    any
		}{
			{"a table cell's alignment", tableCell, "alignment", "none"},
			{"a code block's language", element(2), "language", ""},
			{"an image's title", element(3).Children()[0].(*crdt.YXmlElement), "title", ""},
		} {
			if value, ok := live.element.GetAttributeValue(live.key); !ok || value != live.want {
				t.Fatalf("%s holds %#v (%v) in the live document; want %#v", live.name, value, ok, live.want)
			}
		}
		doc.Transact(func(txn *crdt.Transaction) { element(4).DeleteAttribute(txn, "kind") })
		whole, err := ReadUnshared(fragment)
		if err != nil {
			t.Fatal(err)
		}
		if kind := whole.Node().Children[4].Attrs.Block["kind"]; kind != "note" {
			t.Fatalf("a callout written without its kind reads as kind %#v; want the written default %q", kind, "note")
		}
		check(t, "live nulls and a written default", doc, fragment, 0)
	})
}

// blockReadAnswer is the result of reading one top-level block.
type blockReadAnswer struct {
	block   *Node
	refused bool
	err     error
}

// TestBlockReadsEqualTheWholeRead checks that each top-level block read alone inside a transaction
// equals that block of ReadUnshared of the whole document, and says whether ReadInTransaction would
// refuse it, over the corpus and the string-embed fixtures of read_unshared_test.go (textScriptCases'
// "string embeds", "empty string embed", "map embed", and "crafted contents a text ignores"), each
// alone and beside a plain paragraph.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestBlockReadsEqualTheWholeRead(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	read := primitive(t, probe, "ReadBlockInTransaction", wholeReadBlockInTransaction)
	// check reads every top-level block of fragment and holds each to the whole read, answering
	// each block reader's answer.
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment) []blockReadAnswer {
		t.Helper()
		freezeEqualityDocumentBlocks(t, name, doc, fragment)
		whole, wholeErr := ReadUnshared(fragment)
		var transactionErr error
		doc.Transact(func(txn *crdt.Transaction) { _, transactionErr = ReadInTransaction(txn, fragment) })
		answers := make([]blockReadAnswer, len(fragment.Children()))
		refusedAny, sameRefusalFound := false, false
		for index := range answers {
			block, refused, err := read(doc, fragment, index)
			answers[index] = blockReadAnswer{block: block, refused: refused, err: err}
			refusedAny = refusedAny || refused
			if wholeErr != nil {
				sameRefusalFound = sameRefusalFound || sameRefusal(err, wholeErr)
				continue
			}
			if err != nil {
				t.Errorf("%s: block %d: %v; the whole read reads it", name, index, err)
				continue
			}
			if want := whole.Node().Children[index]; !sameTree(block, want) {
				t.Errorf("%s: block %d reads as\n%s\nthe whole read as\n%s", name, index, readerDump(block), readerDump(want))
			}
		}
		if wholeErr != nil {
			if !sameRefusalFound {
				t.Errorf("%s: ReadUnshared refuses the document (%v), and no block read refuses it so", name, wholeErr)
			}
			return answers
		}
		if refusedAny != (transactionErr != nil) {
			t.Errorf("%s: a block flagged as refused by the transaction reader: %v; ReadInTransaction of the whole document: %v", name, refusedAny, transactionErr)
		}
		return answers
	}

	shapes := 0
	for _, shape := range editCostCorpus(t) {
		doc, fragment := yjsDocument(t, shape.tree)
		for index, answer := range check(t, shape.name, doc, fragment) {
			if answer.refused {
				t.Errorf("%s: block %d, which Update wrote, is flagged as refused by the transaction reader", shape.name, index)
			}
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)

	scripts := map[string][]byte{}
	for _, test := range textScriptCases() {
		scripts[test.name] = test.script
	}
	for _, row := range []struct {
		script string
		// refused is whether the transaction reader refuses the paragraph; fails whether
		// ReadUnshared refuses it.
		refused, fails bool
	}{
		{"string embeds", true, false},
		{"empty string embed", true, false},
		{"map embed", true, true},
		{"crafted contents a text ignores", true, false},
	} {
		script, ok := scripts[row.script]
		if !ok {
			t.Fatalf("read_unshared_test.go holds no text script %q", row.script)
		}
		for _, beside := range []bool{false, true} {
			name := row.script
			if beside {
				name += ", beside a plain paragraph"
			}
			t.Run(name, func(t *testing.T) {
				doc := runTextScript(script)
				fragment := doc.GetXmlFragment("prosemirror")
				if beside {
					plain := crdt.NewYXmlElement("paragraph")
					doc.Transact(func(txn *crdt.Transaction) {
						fragment.InsertElement(txn, 1, plain)
						text := crdt.NewYXmlText()
						plain.InsertText(txn, 0, text)
						text.Insert(txn, 0, "Plain.", nil)
					})
				}
				answers := check(t, name, doc, fragment)
				if got := answers[0].err != nil; got != row.fails {
					t.Errorf("the embed's paragraph read: %v; want a refusal %v", answers[0].err, row.fails)
				}
				if !row.fails && answers[0].refused != row.refused {
					t.Errorf("the embed's paragraph flagged refused %v; want %v", answers[0].refused, row.refused)
				}
				if beside && !row.fails && answers[1].refused {
					t.Error("the plain paragraph beside it is flagged as refused by the transaction reader")
				}
			})
		}
	}
}

// topLevelHolders is, for each block id doc carries, the top-level index of the first block
// holding it in document order and of the last holder in pre-order.
func topLevelHolders(doc *Node) (first, last map[string]int) {
	first, last = map[string]int{}, map[string]int{}
	walk(doc, func(node *Node, path []int, _, _ int) bool {
		if len(path) == 0 {
			return true
		}
		if id := node.ID(); id != "" {
			if _, seen := first[id]; !seen {
				first[id] = path[0]
			}
			last[id] = path[0]
		}
		return true
	})
	return first, last
}

// quoteAnswer is a quote's answer: its range, or its refusal with the candidates an ambiguity
// lists and the match count a miss names.
func quoteAnswer(r Range, err error) string {
	var ambiguous *ErrTargetAmbiguous
	var missing *ErrQuoteNotFound
	switch {
	case err == nil:
		return fmt.Sprintf("range %d-%d", r.From, r.To)
	case errors.As(err, &ambiguous):
		return fmt.Sprintf("ambiguous %v: %s", ambiguous.Candidates, err)
	case errors.As(err, &missing):
		return fmt.Sprintf("missing %+v: %s", *missing, err)
	}
	return fmt.Sprintf("%T: %s", err, err)
}

// textblockQuotes is quotes the locator test asks of doc: each textblock's first words, as they
// stand and normalised (every space doubled), the textblock's whole text, and the last word of one
// textblock with the first of the next, which a match across textblocks finds; at most limit
// textblocks are read.
func textblockQuotes(doc *Node, limit int) (quotes []string, positions []int) {
	var previousLast string
	walk(doc, func(node *Node, _ []int, pos, _ int) bool {
		if len(positions) >= limit {
			return false
		}
		if !isTextblock(node.Type) {
			return true
		}
		words := strings.Fields(TextContent(node))
		if len(words) == 0 {
			return true
		}
		lead := strings.Join(words[:min(3, len(words))], " ")
		quotes = append(quotes, lead, strings.ReplaceAll(lead, " ", "  "), strings.Join(words, " "))
		if previousLast != "" {
			quotes = append(quotes, previousLast+" "+words[0])
		}
		previousLast = words[len(words)-1]
		positions = append(positions, pos+1)
		return true
	})
	return quotes, positions
}

// TestTheLocatorsAnswerWhatTheWholeTreeAnswers checks the block index of every id, nested and
// repeated ones included, for an operation (the first holder) and a precondition (the last); and
// a quote's range, position and error - exact, normalised, a heading, ambiguous with and without
// occurrence and near, across textblocks, a miss, a list item's selector - as QuoteFinder over the
// whole tree answers them; and the top-level blocks every located range spans, each quote's and,
// for every shape, a range ending exactly where the first block ends and one starting there, the
// position two blocks hold. These boundary cases exercise the streaming pass's position rules.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheLocatorsAnswerWhatTheWholeTreeAnswers(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	blockIndex := equalityPrimitive(t, probe, "BlockIndex", wholeBlockIndex)
	findQuote := equalityPrimitive(t, probe, "FindQuote", wholeFindQuote)
	findListItem := equalityPrimitive(t, probe, "FindListItem", wholeFindListItem)
	findHeading := equalityPrimitive(t, probe, "FindHeading", wholeFindHeading)
	rangeBlocks := equalityPrimitive(t, probe, "RangeBlocks", wholeRangeBlocks)
	blockBounds := equalityPrimitive(t, probe, "BlockBounds", wholeBlockBounds)
	zero, one := 0, 1
	occurrences := []*int{nil, &zero, &one}
	// spans holds the blocks a located range spans to the whole tree's answer.
	spans := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment, target Range) {
		t.Helper()
		first, last, err := rangeBlocks(doc, fragment, target)
		wantFirst, wantLast, wantErr := wholeRangeBlocks(doc, fragment, target)
		if first != wantFirst || last != wantLast || !sameRefusal(err, wantErr) {
			t.Errorf("%s: range %+v spans blocks %d to %d (%v); the whole tree answers %d to %d (%v)", name, target, first, last, err, wantFirst, wantLast, wantErr)
		}
	}
	// quote holds one quote's answer to the whole tree's, with and without each occurrence and
	// near, and the blocks each answer spans, and answers the whole tree's answer without either.
	quote := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node, text string, near *int) (Range, error) {
		t.Helper()
		finder := NewQuoteFinder(tree)
		for _, occurrence := range occurrences {
			for _, hint := range []*int{nil, near} {
				want, wantErr := finder.Find(text, occurrence, hint)
				got, err := findQuote(doc, fragment, text, occurrence, hint)
				if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
					t.Errorf("%s: quote %q (occurrence %v, near %v): %s; the whole tree answers %s", name, text, deref(occurrence), deref(hint), quoteAnswer(got, err), quoteAnswer(want, wantErr))
				}
				if wantErr == nil {
					spans(t, name, doc, fragment, want)
				}
			}
		}
		return finder.Find(text, nil, nil)
	}
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment) {
		t.Helper()
		tree, err := Read(fragment)
		if err != nil {
			t.Fatalf("%s: read: %v", name, err)
		}
		first, last := topLevelHolders(tree)
		for id, want := range first {
			if got, ok := blockIndex(doc, fragment, id, false); !ok || got != want {
				t.Errorf("%s: block %q for an operation: %d, %v; want %d", name, id, got, ok, want)
			}
			if got, ok := blockIndex(doc, fragment, id, true); !ok || got != last[id] {
				t.Errorf("%s: block %q for a precondition: %d, %v; want %d", name, id, got, ok, last[id])
			}
		}
		if got, ok := blockIndex(doc, fragment, "no-block-holds-this-id", false); ok {
			t.Errorf("%s: an id no node carries is at block %d", name, got)
		}
		gotBounds, err := blockBounds(doc, fragment, nil)
		wantBounds, wantErr := wholeBlockBounds(doc, fragment, nil)
		if !slices.Equal(gotBounds, wantBounds) || !sameRefusal(err, wantErr) {
			t.Errorf("%s: the top-level blocks stand at %v (%v); the whole tree positions them at %v (%v)", name, gotBounds, err, wantBounds, wantErr)
		}
		quotes, positions := textblockQuotes(tree, 24)
		for index, text := range quotes {
			near := positions[min(index/3, len(positions)-1)]
			_, _ = quote(t, name, doc, fragment, tree, text, &near)
		}
		for _, text := range []string{"the", "a", "no text of any document holds this quote"} {
			near := Size(tree) / 2
			_, _ = quote(t, name, doc, fragment, tree, text, &near)
		}
		spans(t, name+" past its end", doc, fragment, Range{From: Size(tree) + 2, To: Size(tree) + 2})
		// A range ending exactly where the first block ends, and one starting there: that
		// position stands in two top-level blocks, so a pass taking the last block holding an
		// end answers otherwise than the whole tree, which takes the first.
		boundary := nodeSize(tree.Children[0])
		spans(t, name+" ending on the first block's end", doc, fragment, Range{From: 0, To: boundary})
		spans(t, name+" starting on the first block's end", doc, fragment, Range{From: boundary, To: Size(tree)})
		for _, heading := range tree.Children {
			if heading.Type != "heading" {
				continue
			}
			title := TextContent(heading)
			_, _ = quote(t, name, doc, fragment, tree, "## "+title, nil)
			for _, occurrence := range occurrences {
				want, wantErr := FindHeading(tree, title, occurrence)
				got, err := findHeading(doc, fragment, title, occurrence)
				if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
					t.Errorf("%s: heading %q (occurrence %v): %s; the whole tree answers %s", name, title, deref(occurrence), quoteAnswer(got, err), quoteAnswer(want, wantErr))
				}
			}
		}
		for _, item := range collect(tree, func(node *Node) bool { return node.Type == "list_item" }) {
			words := strings.Fields(TextContent(item))
			if len(words) == 0 {
				continue
			}
			for _, selector := range []string{"- " + words[0], "1. " + words[0], "5. " + strings.Join(words, " ")} {
				for _, occurrence := range occurrences {
					want, _, wantErr := NewQuoteFinder(tree).FindListItem(selector, occurrence)
					got, err := findListItem(doc, fragment, selector, occurrence)
					if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
						t.Errorf("%s: list item selector %q (occurrence %v): %s; the whole tree answers %s", name, selector, deref(occurrence), quoteAnswer(got, err), quoteAnswer(want, wantErr))
					}
				}
			}
		}
	}

	shapes := 0
	for _, shape := range editCostCorpus(t) {
		doc, fragment := yjsDocument(t, shape.tree)
		check(t, shape.name, doc, fragment)
		shapes++
	}
	t.Logf("shapes: %d", shapes)

	row := func(name string, tree *Node, test func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node)) {
		t.Run(name, func(t *testing.T) {
			doc, fragment := yjsDocument(t, tree)
			check(t, name, doc, fragment)
			read, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			test(t, doc, fragment, read)
		})
	}
	row("a match in a block after a skipped block", document(paragraphOf(textOf("First paragraph.")), paragraphOf(textOf("Second holds target here."))),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			got, err := quote(t, "after a skipped block", doc, fragment, tree, "target", nil)
			from := Size(document(tree.Children[0])) + 1 + text.Units16("Second holds ")
			if err != nil || got != (Range{From: from, To: from + text.Units16("target")}) {
				t.Errorf("the whole tree answers %s; want the positions %d-%d", quoteAnswer(got, err), from, from+text.Units16("target"))
			}
		})
	repeated := make([]*Node, 6)
	for index := range repeated {
		repeated[index] = paragraphOf(textOf(fmt.Sprintf("Paragraph %d says the repeated phrase again.", index)))
	}
	row("a repeated phrase in every paragraph chosen by near", document(repeated...),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			for index := range tree.Children {
				near := Size(document(tree.Children[:index]...)) + 3
				_, _ = quote(t, fmt.Sprintf("near paragraph %d", index), doc, fragment, tree, "the repeated phrase", &near)
			}
		})
	row("A and ten spaces, B, and A  B", document(paragraphOf(textOf("A          ")), paragraphOf(textOf("B")), paragraphOf(textOf("A  B"))),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			got, err := NewQuoteFinder(tree).Find("A B", &zero, nil)
			if err != nil || got.From >= Size(document(tree.Children[0])) || got.To <= Size(document(tree.Children[0])) {
				t.Errorf("the whole tree's occurrence 0 of %q is %s; want a match spanning the first two paragraphs", "A B", quoteAnswer(got, err))
			}
			_, _ = quote(t, "A B", doc, fragment, tree, "A B", nil)
		})
	row("two matching headings, the second chosen", document(headingOf(2, "Twice"), paragraphOf(textOf("Between.")), headingOf(2, "Twice")),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			got, err := findQuote(doc, fragment, "## Twice", &one, nil)
			want, wantErr := FindQuote(tree, "## Twice", &one, nil)
			if quoteAnswer(got, err) != quoteAnswer(want, wantErr) || wantErr != nil || want.From < Size(document(tree.Children[:2]...)) {
				t.Errorf("the second heading: %s; the whole tree answers %s, which must be the second", quoteAnswer(got, err), quoteAnswer(want, wantErr))
			}
		})
	nested := document(
		&Node{Type: "blockquote", Children: []*Node{headingOf(2, "Title")}},
		paragraphOf(textOf("Between.")),
		headingOf(2, "Title"),
	)
	row("a heading anchor with a nested Title before a top-level Title", nested,
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			got, err := findHeading(doc, fragment, "Title", nil)
			start := Size(document(tree.Children[:2]...))
			if err != nil || got != (Range{From: start, To: start + nodeSize(tree.Children[2])}) {
				t.Errorf("heading:Title answers %s; want the top-level heading's node, %d-%d", quoteAnswer(got, err), start, start+nodeSize(tree.Children[2]))
			}
		})
	row("two top-level Title headings with no occurrence", document(headingOf(1, "Title"), paragraphOf(textOf("Between.")), headingOf(1, "Title")),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			var ambiguous *ErrTargetAmbiguous
			if _, err := findHeading(doc, fragment, "Title", nil); !errors.As(err, &ambiguous) {
				t.Errorf("heading:Title over two top-level headings answers %v; want the base's ambiguity refusal", err)
			}
		})
	spaced := []*Node{paragraphOf(textOf("Here is the needle once."))}
	for index := range 8 {
		spaced = append(spaced, paragraphOf(textOf(fmt.Sprintf("Filler paragraph %d.", index))))
	}
	spaced = append(spaced, paragraphOf(textOf("And the needle twice.")))
	row("near choosing between matches with skipped blocks between them", document(spaced...),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			for _, near := range []int{0, Size(tree) / 2, Size(tree)} {
				_, _ = quote(t, fmt.Sprintf("near %d", near), doc, fragment, tree, "the needle", &near)
			}
		})
	row("occurrence counting across runs", document(paragraphOf(textOf("one mark one mark")), paragraphOf(textOf("Other.")), paragraphOf(textOf("mark three")), paragraphOf(textOf("Other.")), paragraphOf(textOf("last mark"))),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			for occurrence := range 5 {
				got, err := findQuote(doc, fragment, "mark", &occurrence, nil)
				want, wantErr := FindQuote(tree, "mark", &occurrence, nil)
				if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
					t.Errorf("occurrence %d: %s; the whole tree answers %s", occurrence, quoteAnswer(got, err), quoteAnswer(want, wantErr))
				}
			}
		})
	row("two candidate blocks that are not adjacent", document(paragraphOf(textOf("alpha beta")), paragraphOf(textOf("gamma")), paragraphOf(textOf("delta epsilon"))),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			if _, err := FindQuote(tree, "beta delta", nil, nil); !errors.Is(err, ErrTargetNotFound) {
				t.Fatalf("the whole tree finds %q: %v; want a miss", "beta delta", err)
			}
			_, _ = quote(t, "beta delta", doc, fragment, tree, "beta delta", nil)
		})
	row("an exact match in one run and normalised matches in others", document(paragraphOf(textOf("exact words here")), paragraphOf(textOf("Other.")), paragraphOf(textOf("exact  words")), paragraphOf(textOf("Other.")), paragraphOf(textOf("exact\twords"))),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			_, _ = quote(t, "exact words", doc, fragment, tree, "exact words", nil)
			_, _ = quote(t, "exact  words", doc, fragment, tree, "exact  words", nil)
		})
	row("a list-item selector that misses as text beside an untouched paragraph", parsedTree(t, "Intro paragraph.\n\n1. deploy\n2. test\n"),
		func(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree *Node) {
			if _, err := FindQuote(tree, "5. deploy", nil, nil); !errors.Is(err, ErrTargetNotFound) {
				t.Fatalf("the whole tree finds %q as text: %v; want a miss", "5. deploy", err)
			}
			want, _, wantErr := NewQuoteFinder(tree).FindListItem("5. deploy", nil)
			got, err := findListItem(doc, fragment, "5. deploy", nil)
			if wantErr != nil || quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
				t.Errorf("the selector answers %s; the whole tree selects %s", quoteAnswer(got, err), quoteAnswer(want, wantErr))
			}
		})
}

// substitutedBlocks is the new blocks a change brings, in order: the block of each of its changed
// and inserted runs, which is what a substituted finder takes beside the runs.
func substitutedBlocks(change blockChange) []*Node {
	var blocks []*Node
	for _, index := range touchedBlocks(change) {
		blocks = append(blocks, change.next.Children[index])
	}
	return blocks
}

// substitutedChanges is the changes the substituted locators are held over on doc: its first
// block with text edited, a paragraph inserted in the middle, a bullet list inserted at the end,
// and its first block deleted where it holds more than one.
func substitutedChanges(t *testing.T, doc *Node, mint func() string) []blockChange {
	t.Helper()
	var changes []blockChange
	for index, block := range doc.Children {
		if edited(block) != nil {
			changes = append(changes, editedAt(t, doc, index))
			break
		}
	}
	inserted := insertedBlocks(t, doc, mint)
	changes = append(changes,
		newBlockChanger(doc, "inserted", "a paragraph inserted in the middle").keep(len(doc.Children)/2).insert(inserted[0]).done(),
		newBlockChanger(doc, "inserted", "a bullet list inserted at the end").keep(len(doc.Children)).insert(inserted[1]).done())
	if len(doc.Children) > 1 {
		changes = append(changes, newBlockChanger(doc, "deleted", "block 0 deleted").remove().done())
	}
	return changes
}

// TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers holds the locators over the document a
// change makes (a later operation of one edit locates its targets
// over the blocks the operations before it left and the live document's other blocks): for every
// shape of the corpus and a change that edits a block, one that inserts a paragraph, one that
// inserts a list and one that deletes a block, every answer equals the whole tree's over that
// document read whole - the bounds of every top-level block, the block index of every id for an
// operation and a precondition, the blocks each located range spans, a quote with each occurrence
// and near, a list item's selector and a heading anchor.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	blockIndex := equalityPrimitive(t, probe, "SubstitutedBlockIndex", wholeSubstitutedBlockIndex)
	findQuote := equalityPrimitive(t, probe, "SubstitutedQuote", wholeSubstitutedQuote)
	findListItem := equalityPrimitive(t, probe, "SubstitutedListItem", wholeSubstitutedListItem)
	findHeading := equalityPrimitive(t, probe, "SubstitutedHeading", wholeSubstitutedHeading)
	rangeBlocks := equalityPrimitive(t, probe, "SubstitutedRangeBlocks", wholeSubstitutedRangeBlocks)
	blockBounds := equalityPrimitive(t, probe, "SubstitutedBlockBounds", wholeSubstitutedBlockBounds)
	zero, one := 0, 1
	occurrences := []*int{nil, &zero, &one}
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment, change blockChange) {
		t.Helper()
		runs, blocks := change.runs, substitutedBlocks(change)
		whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
		if err != nil {
			t.Fatalf("%s: the document the change makes: %v", name, err)
		}
		tree := whole.Node()
		first, last := topLevelHolders(tree)
		for id, want := range first {
			if got, ok := blockIndex(doc, fragment, runs, blocks, id, false); !ok || got != want {
				t.Errorf("%s: block %q for an operation: %d, %v; want %d", name, id, got, ok, want)
			}
			if got, ok := blockIndex(doc, fragment, runs, blocks, id, true); !ok || got != last[id] {
				t.Errorf("%s: block %q for a precondition: %d, %v; want %d", name, id, got, ok, last[id])
			}
		}
		if got, ok := blockIndex(doc, fragment, runs, blocks, "no-block-holds-this-id", false); ok {
			t.Errorf("%s: an id no node carries is at block %d", name, got)
		}
		gotBounds, err := blockBounds(doc, fragment, runs, blocks, nil)
		wantBounds, wantErr := wholeSubstitutedBlockBounds(doc, fragment, runs, blocks, nil)
		if !slices.Equal(gotBounds, wantBounds) || !sameRefusal(err, wantErr) {
			t.Errorf("%s: the top-level blocks stand at %v (%v); the whole tree positions them at %v (%v)", name, gotBounds, err, wantBounds, wantErr)
		}
		// spans holds the blocks a located range spans to the whole tree's answer.
		spans := func(target Range) {
			gotFirst, gotLast, err := rangeBlocks(doc, fragment, runs, blocks, target)
			wantFirst, wantLast, wantErr := wholeSubstitutedRangeBlocks(doc, fragment, runs, blocks, target)
			if gotFirst != wantFirst || gotLast != wantLast || !sameRefusal(err, wantErr) {
				t.Errorf("%s: range %+v spans blocks %d to %d (%v); the whole tree answers %d to %d (%v)", name, target, gotFirst, gotLast, err, wantFirst, wantLast, wantErr)
			}
		}
		for _, bounds := range wantBounds {
			spans(bounds)
		}
		spans(Range{From: Size(tree) + 2, To: Size(tree) + 2})
		finder := NewQuoteFinder(tree)
		quotes, positions := textblockQuotes(tree, 12)
		for index, text := range append(quotes, "the", "no text of any document holds this quote") {
			near := Size(tree) / 2
			if index < len(quotes) {
				near = positions[min(index/3, len(positions)-1)]
			}
			for _, occurrence := range occurrences {
				for _, hint := range []*int{nil, &near} {
					want, wantErr := finder.Find(text, occurrence, hint)
					got, err := findQuote(doc, fragment, runs, blocks, text, occurrence, hint)
					if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
						t.Errorf("%s: quote %q (occurrence %v, near %v): %s; the whole tree answers %s", name, text, deref(occurrence), deref(hint), quoteAnswer(got, err), quoteAnswer(want, wantErr))
					}
					if wantErr == nil {
						spans(want)
					}
				}
			}
		}
		for _, heading := range tree.Children {
			if heading.Type != "heading" {
				continue
			}
			title := TextContent(heading)
			for _, occurrence := range occurrences {
				want, wantErr := FindHeading(tree, title, occurrence)
				got, err := findHeading(doc, fragment, runs, blocks, title, occurrence)
				if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
					t.Errorf("%s: heading %q (occurrence %v): %s; the whole tree answers %s", name, title, deref(occurrence), quoteAnswer(got, err), quoteAnswer(want, wantErr))
				}
			}
		}
		items := collect(tree, func(node *Node) bool { return node.Type == "list_item" })
		for _, item := range items[:min(len(items), 6)] {
			words := strings.Fields(TextContent(item))
			if len(words) == 0 {
				continue
			}
			for _, selector := range []string{"- " + words[0], "1. " + words[0], "5. " + strings.Join(words, " ")} {
				for _, occurrence := range occurrences {
					want, _, wantErr := NewQuoteFinder(tree).FindListItem(selector, occurrence)
					got, err := findListItem(doc, fragment, runs, blocks, selector, occurrence)
					if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
						t.Errorf("%s: list item selector %q (occurrence %v): %s; the whole tree selects %s", name, selector, deref(occurrence), quoteAnswer(got, err), quoteAnswer(want, wantErr))
					}
				}
			}
		}
	}
	mint := countingMint("substituted")
	changes := 0
	for _, shape := range editCostCorpus(t) {
		doc, fragment := yjsDocument(t, shape.tree)
		tree, err := Read(fragment)
		if err != nil {
			t.Fatalf("%s: read: %v", shape.name, err)
		}
		for _, change := range substitutedChanges(t, tree, mint) {
			check(t, shape.name+": "+change.name, doc, fragment, change)
			changes++
		}
	}
	t.Logf("changes: %d", changes)
}

// TestMarkTreeRangeEqualsTheReadBackAfterMarkRange holds the tree a mark write leaves: for every
// shape of the corpus, over each of its first text runs, over part of a run, over a range
// spanning two runs and over each quote the locator test asks for, a link, a bold mark and a
// comment anchor written into the tree give the tree the document reads back as after MarkRange
// writes the same mark over the same range, block ids included; with MarkRange's own refusals,
// over a code block, over front matter, over a range of no width, over one past the document's
// text and with a mark the schema does not hold; and it leaves the tree it was given as it was.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestMarkTreeRangeEqualsTheReadBackAfterMarkRange(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	markTree := equalityPrimitive(t, editCostProbe(t), "MarkTreeRange", wholeMarkTreeRange)
	marks := []Mark{
		{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/marked"), Title: Null[string]()}}},
		{Type: "strong"},
		{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c-tree"), By: Some("user:edit-cost")}}},
		{Type: "noSuchMarkInTheSchema"},
	}
	check := func(t *testing.T, name string, tree *Node, r Range) {
		t.Helper()
		for _, mark := range marks {
			before := readerDump(tree)
			got, err := markTree(tree, r, mark)
			want, wantErr := wholeMarkTreeRange(tree, r, mark)
			switch {
			case !sameRefusal(err, wantErr):
				t.Errorf("%s: mark %q over %d-%d refuses %v; the read back after MarkRange refuses %v", name, mark.Type, r.From, r.To, err, wantErr)
			case wantErr != nil:
			case !got.EqualWithBlockIDs(want):
				t.Errorf("%s: mark %q over %d-%d gives\n%s\nthe read back after MarkRange gives\n%s", name, mark.Type, r.From, r.To, readerDump(got), readerDump(want))
			}
			// The place a refusal names is the run's own, which its text does not carry.
			var refused, wanted *MarkNotAllowedError
			if errors.As(err, &refused) && errors.As(wantErr, &wanted) && *refused != *wanted {
				t.Errorf("%s: mark %q over %d-%d refuses at %+v; MarkRange refuses at %+v", name, mark.Type, r.From, r.To, *refused, *wanted)
			}
			if after := readerDump(tree); after != before {
				t.Errorf("%s: mark %q over %d-%d left the tree it was given as\n%s\nit was given\n%s", name, mark.Type, r.From, r.To, after, before)
			}
		}
	}
	ranges := 0
	for _, shape := range editCostCorpus(t) {
		_, fragment := yjsDocument(t, shape.tree)
		tree, err := Read(fragment)
		if err != nil {
			t.Fatalf("%s: read: %v", shape.name, err)
		}
		runs := markableRuns(tree)
		for index, run := range runs[:min(len(runs), 6)] {
			name := fmt.Sprintf("%s: run %d of a %s", shape.name, index, run.textblock)
			check(t, name, tree, run.r)
			ranges++
			if run.r.To-run.r.From > 2 {
				check(t, name+", its middle", tree, Range{From: run.r.From + 1, To: run.r.To - 1})
				ranges++
			}
			// The two runs follow each other, so a range from the middle of one to the middle of
			// the next covers both and no run between them.
			if index+1 < len(runs) && run.r.To <= runs[index+1].r.From {
				check(t, name+", across the next", tree, Range{From: (run.r.From + run.r.To) / 2, To: (runs[index+1].r.From + runs[index+1].r.To + 1) / 2})
				ranges++
			}
		}
		quotes, _ := textblockQuotes(tree, 6)
		for _, quote := range quotes {
			located, err := FindQuote(tree, quote, nil, nil)
			if err != nil {
				continue
			}
			check(t, fmt.Sprintf("%s: the quote %q", shape.name, quote), tree, located)
			ranges++
		}
	}
	t.Logf("ranges: %d", ranges)
	refused := parsedTree(t, "---\ntitle: t\n---\n\nA paragraph to mark.\n\n```\ncode line\n```\n")
	_, fragment := yjsDocument(t, refused)
	tree, err := Read(fragment)
	if err != nil {
		t.Fatalf("read the refusal rows' document: %v", err)
	}
	for index, run := range markableRuns(tree) {
		check(t, fmt.Sprintf("the refusal rows: run %d of a %q", index, run.textblock), tree, run.r)
	}
	check(t, "a range of no width", tree, Range{From: 3, To: 3})
	check(t, "a range past the document's text", tree, Range{From: Size(tree) + 2, To: Size(tree) + 6})
	check(t, "the whole document, front matter first", tree, Range{From: 0, To: Size(tree)})
}

// deref is *value, or "unset".
func deref(value *int) string {
	if value == nil {
		return "unset"
	}
	return fmt.Sprint(*value)
}

// editCostRendering is a document's rendering: its markdown, block offsets and layout.
type editCostRendering struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
}

// renderingOf is doc's whole render, failing t where it does not render, with its layout's records
// measured (measureRendering).
func renderingOf(t testing.TB, doc *Node) editCostRendering {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	r := editCostRendering{markdown: markdown, offsets: offsets, layout: layout}
	rememberEqualityLayout(layout, doc)
	measureRendering(t, r, doc)
	return r
}

// measureRendering measures the records of r's layout from doc, the document r renders, where the
// tree's layout measures them on the first read that needs them (the probe's MeasureBlocks), so
// every primitive reads them; a tree whose render records them needs nothing.
func measureRendering(t testing.TB, r editCostRendering, doc *Node) {
	t.Helper()
	measure := primitive(t, editCostProbe(t), "MeasureBlocks", func(string, *Layout, func(int) (*Node, error)) error { return nil })
	if err := measure(r.markdown, r.layout, func(index int) (*Node, error) { return doc.Children[index], nil }); err != nil {
		t.Fatalf("measure the layout's blocks: %v", err)
	}
}

// layoutsAlike reports whether two layouts record one document alike, markdown being its
// rendering and doc its tree: reflect.DeepEqual where the render records every value, sameLayout
// where the tree's layouts measure their records on the first read (layout_records_test.go).
var layoutsAlike = func(_ testing.TB, got, want *Layout, _ string, _ *Node) bool {
	return reflect.DeepEqual(got, want)
}

// renderingAfter is the rendering of change.next, a change to the document r renders: the room's
// Layout.Splice of the change where it splices, the whole render where it declines, its records
// measured either way; false where the new document does not render (a change that deletes its
// only block).
func renderingAfter(t testing.TB, r editCostRendering, change blockChange) (editCostRendering, bool) {
	t.Helper()
	markdown, offsets, layout, ok := r.layout.Splice(r.markdown, r.offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
	if !ok {
		var err error
		if markdown, offsets, layout, err = RenderWithLayout(change.next); err != nil {
			return editCostRendering{}, false
		}
	}
	next := editCostRendering{markdown: markdown, offsets: offsets, layout: layout}
	rememberEqualityLayout(layout, change.next)
	measureRendering(t, next, change.next)
	return next, true
}

// touchedBlocks is the indexes in change.next of the blocks change changed or inserted.
func touchedBlocks(change blockChange) []int {
	var touched []int
	for index, changed := range change.changed {
		if changed {
			touched = append(touched, index)
		}
	}
	return touched
}

// editCostChanges is the single-block changes the tests splice into doc: each block edited, each
// block deleted, a paragraph, a bullet list, an ordered list and a callout inserted at the start,
// in the middle and at the end, and the first block moved to the end.
func editCostChanges(t *testing.T, doc *Node, mint func() string) []blockChange {
	t.Helper()
	blocks := len(doc.Children)
	var changes []blockChange
	for index, block := range doc.Children {
		if changed := edited(block); changed != nil {
			changes = append(changes, newBlockChanger(doc, "changed", fmt.Sprintf("block %d changed", index)).keep(index).replace(changed).done())
		}
		changes = append(changes, newBlockChanger(doc, "deleted", fmt.Sprintf("block %d deleted", index)).keep(index).remove().done())
	}
	for kind, inserted := range insertedBlocks(t, doc, mint) {
		for _, at := range slices.Compact([]int{0, blocks / 2, blocks}) {
			changes = append(changes, newBlockChanger(doc, "inserted", fmt.Sprintf("inserted block %d at %d", kind, at)).keep(at).insert(inserted).done())
		}
	}
	if blocks >= 2 {
		changes = append(changes, newBlockChanger(doc, "moved", "block 0 moved to the end").remove().keep(blocks-1).insert(cloneNode(doc.Children[0])).done())
	}
	return changes
}

// countingMint is a block-id generator of its own prefix.
func countingMint(prefix string) func() string {
	minted := 0
	return func() string {
		minted++
		return fmt.Sprintf("%s-%d", prefix, minted)
	}
}

// withListSpread is list, a list, copied with it and each of its items of spread.
func withListSpread(list *Node, spread bool) *Node {
	out := cloneNode(list)
	setListSpread(out, Some(spread))
	for _, item := range out.Children {
		setListSpread(item, Some(spread))
	}
	return out
}

// TestTouchedBlockParseEqualsTheWholeParse checks that the server's read of each block's bytes at
// its position (the probe's ReadTouchedBlock) gives the nodes the whole ParseRendering reads from
// them wherever the layout's records say the block reads at its place, and that wherever they do
// not, or the whole parse refuses, the server's read-back verdict or the agent edit's splice takes
// the whole path (serverWholePath): every block, each alone, and the touched blocks after each
// single-block change. AgreeWithReadBack and staleSpreads over the touched blocks give the
// whole ones for every list block of the corpus, loose and tight; and the layout's summed weight,
// node count and padding give the whole parse's, and MeasureDocument's DocumentSize, before and
// after each change, including front-matter, verbatim-text, padding and weight cases.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTouchedBlockParseEqualsTheWholeParse(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	read := equalityPrimitive(t, probe, "ReadTouchedBlock", wholeReadTouchedBlock)
	stored := primitive(t, probe, "StoredVerdictCause", wholeStoredVerdictCause)
	agentSplice := equalityPrimitive(t, probe, "AgentSplice", wholeAgentSplice)
	agree := equalityPrimitive(t, probe, "AgreeWithReadBack", wholeAgreeWithReadBack)
	stale := equalityPrimitive(t, probe, "StaleSpreads", wholeStaleSpreads)
	measure := equalityPrimitive(t, probe, "LayoutMeasure", wholeLayoutMeasure)
	parses := func(t *testing.T, name string, r editCostRendering, doc *Node, touched []int) {
		t.Helper()
		groups, wholeErr := renderingBlocks(r.markdown, r.layout)
		for _, index := range touched {
			got, stands, err := read(r.markdown, r.layout, index)
			if wholeErr != nil || !stands {
				if cause := serverWholePath(stored, agentSplice, r, doc); cause == "" {
					t.Errorf("%s: block %d: the whole parse refuses (%v) or the layout's records say the block does not read at its place (reads there: %v), and the server's verdicts decide the document from its blocks", name, index, wholeErr, stands)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: block %d: the server's read refuses it (%v); the whole parse reads it", name, index, err)
				continue
			}
			want := groups[index]
			if len(got) != len(want) {
				t.Errorf("%s: block %d reads as %d nodes; the whole parse reads %d from it", name, index, len(got), len(want))
				continue
			}
			for node := range got {
				if !got[node].Equal(want[node]) {
					t.Errorf("%s: node %d of block %d reads as\n%s\nthe whole parse reads\n%s", name, node, index, readerDump(got[node]), readerDump(want[node]))
				}
			}
		}
	}
	measures := func(t *testing.T, name string, r editCostRendering) {
		t.Helper()
		weight, nodes, padding, size := measure(r.markdown, r.layout)
		if want := MeasureDocument(r.markdown); size != want {
			t.Errorf("%s: the layout measures %+v; MeasureDocument %+v", name, size, want)
		}
		if whole := wholeParseMeasure(r.markdown); whole.finished && (weight != whole.weight || nodes != whole.nodes || padding != whole.padding) {
			t.Errorf("%s: the layout sums weight %d, nodes %d, padding %d; the whole parse %d, %d, %d", name, weight, nodes, padding, whole.weight, whole.nodes, whole.padding)
		}
	}
	spreads := func(t *testing.T, name string, before *Node, r editCostRendering, doc *Node, first, last int) {
		t.Helper()
		for _, halves := range []bool{false, true} {
			want := CurrentSchemaContext().AgreeWithReadBack(before, doc, first, last, halves)
			if got := agree(before, r.layout, doc, first, last, halves); !sameTree(got, want) {
				t.Errorf("%s: AgreeWithReadBack over blocks %d to %d (halves %v) gives\n%s\nthe whole one\n%s", name, first, last, halves, readerDump(got), readerDump(want))
			}
		}
		wantStale, wantKnown := active.Load().staleSpreads(before, nil)
		if gotStale, gotKnown := stale(before, r.layout); gotKnown != wantKnown || !reflect.DeepEqual(gotStale, wantStale) {
			t.Errorf("%s: staleSpreads gives %v (known %v); the whole one %v (known %v)", name, gotStale, gotKnown, wantStale, wantKnown)
		}
	}
	// checkDocument holds every check on doc: each block alone and every block parsed, the measure,
	// every single-block change, and every list block replaced loose and tight.
	checkDocument := func(t *testing.T, name string, doc *Node, mint func() string) (lists int) {
		t.Helper()
		r := renderingOf(t, doc)
		parses(t, name, r, doc, indexes(len(r.layout.ends)))
		for index := range len(r.layout.ends) {
			parses(t, fmt.Sprintf("%s block %d alone", name, index), r, doc, []int{index})
		}
		measures(t, name, r)
		for _, change := range editCostChanges(t, doc, mint) {
			next, ok := renderingAfter(t, r, change)
			if !ok {
				continue
			}
			parses(t, name+": "+change.name, next, change.next, touchedBlocks(change))
			measures(t, name+": "+change.name, next)
		}
		for index, block := range doc.Children {
			if !isList(block) {
				continue
			}
			lists++
			for _, spread := range []bool{true, false} {
				spreads(t, fmt.Sprintf("%s: list %d spread %v", name, index, spread), doc, r, replaceBlocks(doc, map[int]*Node{index: withListSpread(block, spread)}), index, index)
			}
		}
		return lists
	}

	mint := countingMint("parse")
	shapes, listShapes := 0, 0
	for _, shape := range editCostCorpus(t) {
		if checkDocument(t, shape.name, shape.tree, mint) > 0 {
			listShapes++
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("shapes holding a list: %d", listShapes)

	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	for _, row := range []struct {
		name string
		doc  *Node
	}{
		{"---\\nx\\n--- as the first block", parsedTree(t, "---\nx\n---\n\nBody paragraph.\n")},
		{"---\\nx\\n--- as the second block", document(paragraphOf(textOf("Intro.")), frontmatterOf("---\nx\n---"), paragraphOf(textOf("After.")))},
		{"a first front-matter node with no closing fence, a paragraph and a rule", document(frontmatterOf("---\nx"), paragraphOf(textOf("Body.")), &Node{Type: "hr"}, paragraphOf(textOf("After.")))},
		{"a paragraph, a front-matter node ---\\n~~~\\n--- and a paragraph", document(paragraphOf(textOf("Intro.")), frontmatterOf("---\n~~~\n---"), paragraphOf(textOf("After.")))},
		{"a front-matter node opening an unterminated <!--", document(paragraphOf(textOf("Intro.")), frontmatterOf("<!--"), paragraphOf(textOf("After.")))},
		{"an inline html node ~~~ before a paragraph", document(paragraphOf(html("~~~")), paragraphOf(textOf("After.")))},
		{"a paragraph holding [x] after a front-matter node defining [x]", document(paragraphOf(textOf("Intro.")), frontmatterOf("[x]: https://example.com"), paragraphOf(textOf("See [x] here.")))},
		{"a bullet list after a front-matter node holding - one", document(paragraphOf(textOf("Intro.")), frontmatterOf("- one"), bulletList(false, listItem(false, paragraph("two"))))},
		{"a paragraph holding [^n] after a front-matter node holding [^n]: note", document(paragraphOf(textOf("Intro.")), frontmatterOf("[^n]: note"), paragraphOf(textOf("See [^n] here.")))},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkDocument(t, row.name, row.doc, mint)
		})
	}
	t.Run("the unterminated <!-- carries its HTML block into the next block", func(t *testing.T) {
		r := renderingOf(t, document(paragraphOf(textOf("Intro.")), frontmatterOf("<!--"), paragraphOf(textOf("After."))))
		root, err := blockReader.parseWithManifest(active.Load(), []byte(r.markdown), false, readBackBudget(), fromStart)
		if err != nil {
			t.Fatalf("the parser's own tree of %q: %v", r.markdown, err)
		}
		carried := false
		for block := root.FirstChild(); block != nil; block = block.NextSibling() {
			if lines := block.Lines(); block.Kind() == ast.KindHTMLBlock && lines.Len() > 0 && lines.At(lines.Len()-1).Stop > r.layout.start(2) {
				carried = true
			}
		}
		if !carried {
			t.Fatalf("the parser's own tree of %q holds no HTML block reaching into the third block (from byte %d)", r.markdown, r.layout.start(2))
		}
	})
	t.Run("a list replacement beside a table the growth measure cannot count", func(t *testing.T) {
		header := make([][2]int, 101)
		for index := range header {
			header[index] = [2]int{1, 1}
		}
		rows := [][][2]int{header}
		for range 120 {
			rows = append(rows, [][2]int{{1, 1}})
		}
		doc := document(spanTable(rows...), bulletList(false, listItem(false, paragraph("one")), listItem(false, paragraph("two"))))
		r := renderingOf(t, doc)
		if size := MeasureDocument(r.markdown); size.Counted {
			t.Fatalf("the table of 12,000 padding cells measures %+v; want it uncounted", size)
		}
		if _, err := ParseRendering(r.markdown); err != nil {
			t.Fatalf("the table of 12,000 padding cells does not read back: %v", err)
		}
		checkDocument(t, "12,000 padding cells beside a list", doc, mint)
		replaced := replaceBlocks(doc, map[int]*Node{1: withListSpread(doc.Children[1], true)})
		spreads(t, "the list replaced loose", doc, r, replaced, 1, 1)
	})
	t.Run("a list a stale spread already read back otherwise in, and an item left alone in a list made loose", func(t *testing.T) {
		stale := bulletList(true, listItem(false, paragraph("one")), listItem(false, paragraph("two")))
		doc := document(paragraphOf(textOf("Intro.")), stale, paragraphOf(textOf("After.")))
		r := renderingOf(t, doc)
		edited := replaceBlocks(doc, map[int]*Node{1: bulletList(true, listItem(false, paragraph("one, more")), listItem(false, paragraph("two")))})
		spreads(t, "a stale spread", doc, r, edited, 1, 1)
		tight := document(paragraphOf(textOf("Intro.")), bulletList(false, listItem(false, paragraph("one")), listItem(false, paragraph("two"))))
		loose := replaceBlocks(tight, map[int]*Node{1: bulletList(false, listItem(false, paragraph("one"), paragraph("more")), listItem(false, paragraph("two")))})
		spreads(t, "an item left alone in a list made loose", tight, renderingOf(t, tight), loose, 1, 1)
	})
	t.Run("a table whose rows the server inserted under its own header", func(t *testing.T) {
		doc := parsedTree(t, "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |\n")
		valid, err := ValidateDocument(doc, "InsertTableRows")
		if err != nil {
			t.Fatal(err)
		}
		cell := textblockRanges(doc, 0)[len(textblockRanges(doc, 0))-1]
		inserted, ok, err := valid.InsertTableRows(cell, "| e | f |\n| g | h |", true, NewWriteBudget())
		if err != nil || !ok {
			t.Fatalf("insert table rows: %v, inserted %v", err, ok)
		}
		checkDocument(t, "inserted rows", inserted, mint)
	})
	t.Run("a counted document of a weight above 65,536", func(t *testing.T) {
		headings := make([]*Node, 16_385)
		for index := range headings {
			headings[index] = headingOf(1, "a")
		}
		doc := document(headings...)
		r := renderingOf(t, doc)
		if size := MeasureDocument(r.markdown); !size.Counted || size.Elements <= MaxDocumentElements {
			t.Fatalf("16,385 headings measure %+v; want counted above %d", size, MaxDocumentElements)
		}
		measures(t, "16,385 headings", r)
		next, ok := renderingAfter(t, r, newBlockChanger(doc, "changed", "heading 8,000 changed").keep(8_000).replace(edited(doc.Children[8_000])).done())
		if !ok {
			t.Fatal("the document with one heading edited does not render")
		}
		measures(t, "16,385 headings, one edited", next)
	})
	t.Run("a document whose node count passes the parser's guard", func(t *testing.T) {
		// Hard breaks count two nodes each while the parser reads them (nodeGuard).
		blocks := make([]*Node, 4)
		for index := range blocks {
			inline := []*Node{textOf("a")}
			for range 20_000 {
				inline = append(inline, &Node{Type: "hardbreak"}, textOf("a"))
			}
			blocks[index] = paragraphOf(inline...)
		}
		r := renderingOf(t, document(blocks...))
		if size := MeasureDocument(r.markdown); size.Counted {
			t.Fatalf("80,000 hard breaks measure %+v; want the guard passed, uncounted", size)
		}
		weight, nodes, padding, size := measure(r.markdown, r.layout)
		if want := MeasureDocument(r.markdown); size != want || size.TooHeavy() != want.TooHeavy() {
			t.Errorf("the layout measures %+v (weight %d, nodes %d, padding %d); MeasureDocument %+v", size, weight, nodes, padding, want)
		}
	})
}

// textblockRanges is the content range of each textblock of doc holding text, in document order,
// at most limit of them where limit is above 0.
func textblockRanges(doc *Node, limit int) []Range {
	var ranges []Range
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if limit > 0 && len(ranges) >= limit {
			return false
		}
		if isTextblock(node.Type) && len(node.Children) > 0 {
			ranges = append(ranges, Range{From: pos + 1, To: end - 1})
		}
		return true
	})
	return ranges
}

// pathCopyPrimitives holds the probe's path-copying operations, or their whole-document stand-ins.
type pathCopyPrimitives struct {
	splice            func(ValidDocument, Range, *Node) (*Node, error)
	deleteBlock       func(ValidDocument, string) (*Node, error)
	deleteTextblock   func(ValidDocument, Range) (*Node, bool, error)
	insertTableRows   func(ValidDocument, Range, string, bool) (*Node, bool, error)
	deleteTableRow    func(ValidDocument, string, int) (*Node, error)
	deleteTableColumn func(ValidDocument, string, int) (*Node, error)
	moveBlock         func(ValidDocument, string, Range, bool) (*Node, error)
	retypeBlock       func(ValidDocument, string, string, map[string]any) (*Node, error)
}

// wholePathCopy is the whole operations: the ValidDocument methods an edit calls.
func wholePathCopy() pathCopyPrimitives {
	return pathCopyPrimitives{
		splice: wholePathCopySplice, deleteBlock: wholePathCopyDeleteBlock, deleteTextblock: wholePathCopyDeleteTextblock,
		insertTableRows: wholePathCopyInsertTableRows, deleteTableRow: wholePathCopyDeleteTableRow,
		deleteTableColumn: wholePathCopyDeleteTableColumn, moveBlock: wholePathCopyMoveBlock, retypeBlock: wholePathCopyRetypeBlock,
	}
}

// probedPathCopy is the probe's path-copy operations, each the whole one where the tree lacks it.
func probedPathCopy(t testing.TB, probe blockPrimitives) pathCopyPrimitives {
	t.Helper()
	return pathCopyPrimitives{
		splice:            equalityPrimitive(t, probe, "PathCopySplice", wholePathCopySplice),
		deleteBlock:       equalityPrimitive(t, probe, "PathCopyDeleteBlock", wholePathCopyDeleteBlock),
		deleteTextblock:   equalityPrimitive(t, probe, "PathCopyDeleteTextblock", wholePathCopyDeleteTextblock),
		insertTableRows:   equalityPrimitive(t, probe, "PathCopyInsertTableRows", wholePathCopyInsertTableRows),
		deleteTableRow:    equalityPrimitive(t, probe, "PathCopyDeleteTableRow", wholePathCopyDeleteTableRow),
		deleteTableColumn: equalityPrimitive(t, probe, "PathCopyDeleteTableColumn", wholePathCopyDeleteTableColumn),
		moveBlock:         equalityPrimitive(t, probe, "PathCopyMoveBlock", wholePathCopyMoveBlock),
		retypeBlock:       equalityPrimitive(t, probe, "PathCopyRetypeBlock", wholePathCopyRetypeBlock),
	}
}

// pathCopyCase is one operation on one document: run applies it with ops, answering the tree,
// whether it applied (InsertTableRows' inserted and DeleteTextblock's removed; true for the rest)
// and the refusal.
type pathCopyCase struct {
	name string
	run  func(ops pathCopyPrimitives, doc ValidDocument) (*Node, bool, error)
}

// applied is an operation's answer that always applies.
func applied(out *Node, err error) (*Node, bool, error) {
	return out, true, err
}

// fragmentOf is markdown parsed as an insert or a replace parses it into doc, or nil where it does
// not parse.
func fragmentOf(markdown string, doc *Node) *Node {
	fragment, err := ParseFragmentHolding(markdown, false, NewWriteBudget(), doc)
	if err != nil {
		return nil
	}
	return fragment
}

// pathCopyOperations is, for each operation kind of docs' applyOperation, the cases the path-copy
// tests make of a document: each call that kind makes of pmdoc, on the blocks, textblocks, tables
// and boundaries the document holds (at most 12 of each).
var pathCopyOperations = map[string]func(doc *Node) []pathCopyCase{
	"replace": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		words, list := fragmentOf("replaced words", doc), fragmentOf("- a\n- b", doc)
		for index, r := range textblockRanges(doc, 12) {
			part := Range{From: r.From, To: min(r.To, r.From+3)}
			for _, with := range []struct {
				name string
				node *Node
			}{{"words", words}, {"a list", list}} {
				if with.node == nil {
					continue
				}
				node := with.node
				cases = append(cases,
					pathCopyCase{fmt.Sprintf("textblock %d's first characters with %s", index, with.name), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
						return applied(ops.splice(valid, part, cloneNode(node)))
					}},
					pathCopyCase{fmt.Sprintf("textblock %d's whole text with %s", index, with.name), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
						return applied(ops.splice(valid, r, cloneNode(node)))
					}})
			}
		}
		return cases
	},
	"delete": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		ids := blockIDsIn(doc)
		for _, id := range ids[:min(len(ids), 24)] {
			cases = append(cases, pathCopyCase{"the block " + id, func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
				return applied(ops.deleteBlock(valid, id))
			}})
		}
		empty := fragmentOf("", doc)
		for index, r := range textblockRanges(doc, 12) {
			cases = append(cases, pathCopyCase{fmt.Sprintf("textblock %d's text", index), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
				return ops.deleteTextblock(valid, r)
			}})
			if empty != nil {
				part := Range{From: r.From, To: min(r.To, r.From+3)}
				cases = append(cases, pathCopyCase{fmt.Sprintf("textblock %d's first characters", index), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.splice(valid, part, cloneNode(empty)))
				}})
			}
		}
		return cases
	},
	"insert": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		for index, r := range textblockRanges(doc, 12) {
			for _, after := range []bool{false, true} {
				cases = append(cases, pathCopyCase{fmt.Sprintf("table rows beside textblock %d (after %v)", index, after), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return ops.insertTableRows(valid, r, "| inserted | row |", after)
				}})
			}
		}
		if with := fragmentOf("Inserted paragraph.\n\n- and a list", doc); with != nil {
			boundary := 0
			for index, block := range doc.Children[:min(len(doc.Children), 12)] {
				at := Range{From: boundary, To: boundary}
				cases = append(cases, pathCopyCase{fmt.Sprintf("blocks before block %d", index), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.splice(valid, at, cloneNode(with)))
				}})
				boundary += nodeSize(block)
			}
			end := Range{From: Size(doc), To: Size(doc)}
			cases = append(cases, pathCopyCase{"blocks at the end", func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
				return applied(ops.splice(valid, end, cloneNode(with)))
			}})
		}
		return cases
	},
	"delete_row": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		for _, table := range collect(doc, func(node *Node) bool { return node.Type == "table" }) {
			id := table.ID()
			for index := -1; index <= len(table.Children); index++ {
				cases = append(cases, pathCopyCase{fmt.Sprintf("row %d of table %s", index, id), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.deleteTableRow(valid, id, index))
				}})
			}
		}
		return cases
	},
	"delete_column": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		for _, table := range collect(doc, func(node *Node) bool { return node.Type == "table" }) {
			id := table.ID()
			for index := -1; index <= len(table.Children[0].Children); index++ {
				cases = append(cases, pathCopyCase{fmt.Sprintf("column %d of table %s", index, id), func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.deleteTableColumn(valid, id, index))
				}})
			}
		}
		return cases
	},
	"move": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		ids := blockIDsIn(doc)
		type target struct {
			name  string
			r     Range
			after bool
		}
		targets := []target{{"to the start", Range{}, false}, {"to the end", Range{From: Size(doc), To: Size(doc)}, true}}
		if texts := textblockRanges(doc, 0); len(texts) > 0 {
			targets = append(targets, target{"after the middle text", texts[len(texts)/2], true})
		}
		for _, id := range ids[:min(len(ids), 12)] {
			for _, target := range targets {
				cases = append(cases, pathCopyCase{"the block " + id + " " + target.name, func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.moveBlock(valid, id, target.r, target.after))
				}})
			}
		}
		return cases
	},
	"retype": func(doc *Node) []pathCopyCase {
		var cases []pathCopyCase
		ids := blockIDsIn(doc)
		for _, id := range ids[:min(len(ids), 12)] {
			for _, typeName := range []string{"callout", "no_such_block_type"} {
				cases = append(cases, pathCopyCase{"the block " + id + " to " + typeName, func(ops pathCopyPrimitives, valid ValidDocument) (*Node, bool, error) {
					return applied(ops.retypeBlock(valid, id, typeName, map[string]any{"kind": "warning", "title": "Retyped"}))
				}})
			}
		}
		return cases
	},
}

// pathCopyKinds is the operation kinds of pathCopyOperations, in a fixed order.
func pathCopyKinds() []string {
	kinds := make([]string, 0, len(pathCopyOperations))
	for kind := range pathCopyOperations {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return kinds
}

// lastBodyRowTable is a paragraph and a table of a header row and one body row, whose body row a
// delete_row refuses (DeleteTableRow's own refusal of a table's last body row).
func lastBodyRowTable(t testing.TB) (*Node, string) {
	t.Helper()
	doc := parsedTree(t, "Intro.\n\n| a | b |\n| --- | --- |\n| c | d |\n\nAfter.\n")
	return doc, doc.Children[1].ID()
}

// TestPathCopyOperationsEqualTheWholeOperations checks that each docs' applyOperation kind,
// through each pmdoc call it makes on every corpus shape, gives the tree the
// whole operation gives, block ids included, and the same refusal, and leaves the document it was
// given exactly as it was - its whole reading, the one sameTree compares trees by, equal to the
// one taken before the call, held after every operation because unchanged blocks are shared.
// The whole operation runs on a copy taken before the call (ownCopy), so a mutation of the input
// cannot change both the result and its expected answer.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestPathCopyOperationsEqualTheWholeOperations(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	ops, whole := probedPathCopy(t, probe), wholePathCopy()
	check := func(t *testing.T, name string, doc *Node) map[string]int {
		t.Helper()
		valid, err := ValidateDocument(doc, "path copy")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		before := readerDump(doc)
		known := map[string]bool{}
		for _, id := range blockIDsIn(doc) {
			known[id] = true
		}
		ran := map[string]int{}
		for _, kind := range pathCopyKinds() {
			for _, operation := range pathCopyOperations[kind](doc) {
				want, wantApplied, wantErr := operation.run(whole, valid)
				got, gotApplied, err := operation.run(ops, valid)
				switch {
				case !sameRefusal(err, wantErr):
					t.Errorf("%s: %s %s: %v; the whole operation: %v", name, kind, operation.name, err, wantErr)
				case gotApplied != wantApplied:
					t.Errorf("%s: %s %s applied %v; the whole operation %v", name, kind, operation.name, gotApplied, wantApplied)
				case (got == nil) != (want == nil) || got != nil && mintedAsOne(got, known) != mintedAsOne(want, known):
					t.Errorf("%s: %s %s gives\n%s\nthe whole operation\n%s", name, kind, operation.name, mintedAsOne(got, known), mintedAsOne(want, known))
				}
				if dump := readerDump(doc); dump != before {
					t.Fatalf("%s: the %s operation %q changed the document it was given:\n%s\nwant it left as\n%s",
						name, kind, operation.name, dump, before)
				}
				ran[kind]++
			}
		}
		return ran
	}
	ran := map[string]int{}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		for kind, count := range check(t, shape.name, shape.tree) {
			ran[kind] += count
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("operations run, by kind: %v", ran)
	for _, kind := range pathCopyKinds() {
		if ran[kind] == 0 {
			t.Errorf("no %s operation ran over the corpus", kind)
		}
	}
	t.Run("delete_row of a table's last body row", func(t *testing.T) {
		doc, id := lastBodyRowTable(t)
		check(t, "the last body row", doc)
		valid, err := ValidateDocument(doc, "path copy")
		if err != nil {
			t.Fatal(err)
		}
		_, err = ops.deleteTableRow(valid, id, 1)
		if _, wantErr := whole.deleteTableRow(valid, id, 1); !sameRefusal(err, wantErr) || err == nil || !strings.Contains(err.Error(), "would remove the last remaining body row") {
			t.Errorf("delete_row of the last body row: %v; want the whole operation's refusal %v", err, wantErr)
		}
	})
}

// mintedAsOne is tree's readerDump with each block id known does not hold - one an operation
// minted, as InsertTableRows mints its rows' - renamed by its order of first appearance, so two
// trees that differ only in the ids their parses minted dump alike, and two minted ids that
// differ in one tree stay apart.
func mintedAsOne(tree *Node, known map[string]bool) string {
	if tree == nil {
		return "no tree"
	}
	renamed := cloneNode(tree)
	names := map[string]string{}
	Walk(renamed, func(node *Node) bool {
		id := node.ID()
		if id == "" || known[id] {
			return true
		}
		name, ok := names[id]
		if !ok {
			name = fmt.Sprintf("minted-%d", len(names)+1)
			names[id] = name
		}
		node.SetID(name)
		return true
	})
	return readerDump(renamed)
}

// sharedUntouched is how out fails to share doc's top-level blocks it leaves unchanged, or "": each
// of out's top-level blocks that equals the next of doc's, in order, must be that block itself.
func sharedUntouched(doc, out *Node) string {
	next := 0
	for at, block := range out.Children {
		for index := next; index < len(doc.Children); index++ {
			if !sameTree(doc.Children[index], block) {
				continue
			}
			if doc.Children[index] != block {
				return fmt.Sprintf("block %d, unchanged, is a copy of block %d, not the block itself", at, index)
			}
			next = index + 1
			break
		}
	}
	return ""
}

// TestPathCopyOperationsShareUntouchedNodes checks that each operation on every corpus shape
// shares every unchanged top-level block by pointer. A whole-document stand-in copies those
// blocks and fails the first row.
func TestPathCopyOperationsShareUntouchedNodes(t *testing.T) {
	t.Parallel()
	ops := probedPathCopy(t, editCostProbe(t))
	doc := document(paragraphOf(textOf("First, untouched.")), paragraphOf(textOf("Second, replaced here.")), paragraphOf(textOf("Third, untouched.")))
	valid, err := ValidateDocument(doc, "path copy")
	if err != nil {
		t.Fatal(err)
	}
	second := textblockRanges(doc, 0)[1]
	out, err := ops.splice(valid, Range{From: second.From, To: second.From + text.Units16("Second")}, fragmentOf("Changed", doc))
	if err != nil {
		t.Fatalf("replace inside the second paragraph: %v", err)
	}
	if out.Children[0] != doc.Children[0] || out.Children[2] != doc.Children[2] {
		failAsExpectedAtBase(t, "c-same-answers", "TestPathCopyOperationsShareUntouchedNodes/replace-beside-untouched-paragraphs",
			"a replace inside the second of three paragraphs shares the first %v and the third %v; want both shared, not copied", out.Children[0] == doc.Children[0], out.Children[2] == doc.Children[2])
	}
	ran, shapes := 0, 0
	for _, shape := range editCostCorpus(t) {
		valid, err := ValidateDocument(shape.tree, "path copy")
		if err != nil {
			t.Fatalf("%s: %v", shape.name, err)
		}
		for _, kind := range pathCopyKinds() {
			for _, operation := range pathCopyOperations[kind](shape.tree) {
				out, _, err := operation.run(ops, valid)
				if err != nil || out == nil {
					continue
				}
				if failure := sharedUntouched(shape.tree, out); failure != "" {
					t.Errorf("%s: %s %s: %s", shape.name, kind, operation.name, failure)
				}
				ran++
			}
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("operations that applied: %d", ran)
}

// TestEveryEditOperationHasABlockPath parses docs/edits.go and lists the cases of applyOperation's
// switch on op.Op: each must have its path-copy cases (pathCopyOperations), so an operation added
// to the edit route is held by TestPathCopyOperationsEqualTheWholeOperations before it ships.
func TestEveryEditOperationHasABlockPath(t *testing.T) {
	t.Parallel()
	editsPath, err := testcheckout.Path(filepath.Join("..", "docs", "edits.go"))
	if err != nil {
		t.Fatalf("locate docs/edits.go: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), editsPath, nil, 0)
	if err != nil {
		t.Fatalf("parse docs/edits.go: %v", err)
	}
	var kinds []string
	for _, declaration := range file.Decls {
		function, ok := declaration.(*goast.FuncDecl)
		if !ok || function.Name.Name != "applyOperation" || function.Recv != nil {
			continue
		}
		goast.Inspect(function.Body, func(node goast.Node) bool {
			switchStmt, ok := node.(*goast.SwitchStmt)
			if !ok {
				return true
			}
			selector, ok := switchStmt.Tag.(*goast.SelectorExpr)
			if receiver, isIdent := selectorIdent(selector); !ok || !isIdent || receiver != "op" || selector.Sel.Name != "Op" {
				return true
			}
			for _, statement := range switchStmt.Body.List {
				for _, expression := range statement.(*goast.CaseClause).List {
					if literal, ok := expression.(*goast.BasicLit); ok {
						if kind, err := strconv.Unquote(literal.Value); err == nil {
							kinds = append(kinds, kind)
						}
					}
				}
			}
			return false
		})
	}
	if len(kinds) == 0 {
		t.Fatal("docs/edits.go holds no applyOperation switching on op.Op")
	}
	t.Logf("applyOperation's operations: %v", kinds)
	for _, kind := range kinds {
		if _, ok := pathCopyOperations[kind]; !ok {
			t.Errorf("applyOperation's operation %q has no row in TestPathCopyOperationsEqualTheWholeOperations (pathCopyOperations)", kind)
		}
	}
}

// selectorIdent is the identifier a selector selects from, where it is one.
func selectorIdent(selector *goast.SelectorExpr) (string, bool) {
	if selector == nil {
		return "", false
	}
	ident, ok := selector.X.(*goast.Ident)
	if !ok {
		return "", false
	}
	return ident.Name, true
}

// markableRun is one run of text a mark can be written over: its range and the node holding it,
// as MarkRange reads the document's runs (yTextRanges).
type markableRun struct {
	r         Range
	textblock string
}

// markableRuns is every run of text tree holds, in document order, each with the node holding it.
// A proof mark may be written over a run of a paragraph, a heading or a code block, and over no
// other (markAllowedInTextblock), and a run is there to mark only where a Yjs text holds it: a
// paragraph of an image alone holds none.
func markableRuns(tree *Node) []markableRun {
	var runs []markableRun
	holder := map[int]string{}
	walk(tree, func(node *Node, path []int, pos, end int) bool {
		holder[len(path)] = node.Type
		if node.Type == "text" && node.Text != "" {
			runs = append(runs, markableRun{r: Range{From: pos, To: end}, textblock: holder[len(path)-1]})
		}
		return true
	})
	return runs
}

// markable reports whether a proof mark may be written over the run.
func (run markableRun) markable() bool {
	switch run.textblock {
	case "paragraph", "heading", "code_block":
		return true
	}
	return false
}

// markedDocument is a Yjs document of tree with a comment anchor over the first characters of
// each of its first runs of text, and one from the middle of one run to the middle of the next
// where two runs follow each other in blocks a mark may cover, written as the browser editor
// writes a mark (MarkRange).
func markedDocument(t testing.TB, tree *Node) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	doc, fragment := yjsDocument(t, tree)
	var runs []markableRun
	for _, run := range markableRuns(tree) {
		if run.markable() {
			runs = append(runs, run)
		}
	}
	across, hasAcross := Range{}, false
	for index := 0; index+1 < len(runs) && !hasAcross; index++ {
		// The two runs follow each other, so the range reaches no run between them, and both
		// take the mark.
		if runs[index].r.To <= runs[index+1].r.From {
			across, hasAcross = Range{From: (runs[index].r.From + runs[index].r.To) / 2, To: (runs[index+1].r.From + runs[index+1].r.To + 1) / 2}, true
		}
	}
	comment := func(id string) Mark {
		return Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:edit-cost")}}}
	}
	err := doc.TransactE(func(txn *crdt.Transaction) error {
		for index, run := range runs[:min(len(runs), 6)] {
			if err := MarkRange(txn, fragment, Range{From: run.r.From, To: min(run.r.To, run.r.From+5)}, comment(fmt.Sprintf("c-%d", index))); err != nil {
				return err
			}
		}
		if !hasAcross {
			return nil
		}
		return MarkRange(txn, fragment, across, comment("c-across"))
	})
	if err != nil {
		t.Fatalf("mark the document: %v", err)
	}
	return doc, fragment
}

// TestTheStreamedAnchorQuotesEqualFindMarks checks the streamed anchor quotes: for every corpus shape,
// anchored as markedDocument anchors it, and for each mark key the document holds and one it does
// not, the range, quote and attributes the streamed pass builds, and whether it finds the mark at
// all (an orphan is absent), equal FindMarks over the whole tree; with rows for an anchor across two
// paragraphs, across a list item and its neighbour, holding U+0000, across a hard break and across
// an image.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheStreamedAnchorQuotesEqualFindMarks(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	anchorQuotes := equalityPrimitive(t, editCostProbe(t), "AnchorQuotes", wholeAnchorQuotes)
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment) int {
		t.Helper()
		tree, err := Read(fragment)
		if err != nil {
			t.Fatalf("%s: read: %v", name, err)
		}
		keys := []MarkRef{{Type: "proofComment", ID: "an-orphaned-anchor"}}
		for _, marked := range ListMarks(tree) {
			keys = append(keys, marked.MarkRef)
		}
		want := FindMarks(tree, keys)
		got := anchorQuotes(doc, fragment, keys)
		for _, key := range keys {
			wantFound, wantOK := want[key]
			gotFound, gotOK := got[key]
			if gotOK != wantOK || gotFound.Range != wantFound.Range || gotFound.Quote != wantFound.Quote || !reflect.DeepEqual(gotFound.Attrs, wantFound.Attrs) {
				t.Errorf("%s: mark %+v: %+v (found %v); FindMarks over the whole tree: %+v (found %v)", name, key, gotFound, gotOK, wantFound, wantOK)
			}
		}
		return len(keys) - 1
	}
	shapes, marked := 0, 0
	for _, shape := range editCostCorpus(t) {
		if len(ListMarks(shape.tree)) > 0 {
			marked++
		}
		doc, fragment := markedDocument(t, shape.tree)
		check(t, shape.name, doc, fragment)
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("shapes whose markdown holds marks of its own: %d", marked)
	image := &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("i"), Title: Null[string]()}}}
	for _, row := range []struct {
		name string
		tree *Node
	}{
		{"across two paragraphs", document(paragraphOf(textOf("First paragraph text.")), paragraphOf(textOf("Second paragraph text.")))},
		{"across a list item and its neighbour", parsedTree(t, "- item one\n- item two\n\nAfter the list.\n")},
		{"holding U+0000", document(paragraphOf(textOf("a\x00b holds a nul")), paragraphOf(textOf("c\x00d too")))},
		{"across a hard break", document(paragraphOf(textOf("before the break"), &Node{Type: "hardbreak"}, textOf("after the break")), paragraphOf(textOf("Next.")))},
		{"across an image", document(paragraphOf(textOf("before the image "), image, textOf(" after the image")), paragraphOf(textOf("Next.")))},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, fragment := markedDocument(t, row.tree)
			if keys := check(t, row.name, doc, fragment); keys == 0 {
				t.Fatal("the row holds no anchor")
			}
		})
	}
}

// idChanges is, for each top-level block of doc holding a block id, the change that renames the
// first id it holds and changes nothing else: an id-attribute change, which touches that top-level
// block.
func idChanges(doc *Node) []blockChange {
	var changes []blockChange
	for index, block := range doc.Children {
		changed := cloneNode(block)
		renamed := false
		Walk(changed, func(node *Node) bool {
			if id := node.ID(); id != "" && !renamed {
				node.SetID(id + "-renamed")
				renamed = true
			}
			return !renamed
		})
		if renamed {
			changes = append(changes, newBlockChanger(doc, "id", fmt.Sprintf("block %d's id changed", index)).keep(index).replace(changed).done())
		}
	}
	return changes
}

// TestTheIndexedIdsAreTheRenderedOffsets checks that the offsets a rendering carries (id, type,
// range and attributes) equal RenderWithBlockOffsets' offsets, in order, for every shape of the
// corpus after its whole render, and after each single-block change, insert, delete and id-attribute
// change spliced, by the room's Layout.Splice and by the agent edit's (AgentSplice).
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheIndexedIdsAreTheRenderedOffsets(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	agentSplice := equalityPrimitive(t, editCostProbe(t), "AgentSplice", wholeAgentSplice)
	mint := countingMint("offsets")
	spliced := map[string]int{}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		r := renderingOf(t, shape.tree)
		if _, want, err := RenderWithBlockOffsets(shape.tree); err != nil || !reflect.DeepEqual(r.offsets, want) {
			t.Errorf("%s: the rendering carries offsets %+v; RenderWithBlockOffsets %+v (%v)", shape.name, r.offsets, want, err)
		}
		for _, change := range append(editCostChanges(t, shape.tree, mint), idChanges(shape.tree)...) {
			_, want, err := RenderWithBlockOffsets(change.next)
			if err != nil {
				continue
			}
			read := func(index int) (*Node, error) { return change.next.Children[index], nil }
			if _, got, _, ok := r.layout.Splice(r.markdown, r.offsets, change.runs, read); ok {
				spliced["room "+change.kind]++
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: %s: the room's splice answers offsets %+v; RenderWithBlockOffsets %+v", shape.name, change.name, got, want)
				}
			}
			if _, got, _, ok, _, _ := agentSplice(r.markdown, r.offsets, r.layout, change.runs, read); ok {
				spliced["agent "+change.kind]++
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: %s: the agent edit's splice answers offsets %+v; RenderWithBlockOffsets %+v", shape.name, change.name, got, want)
				}
			}
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("changes spliced, by splice and kind: %v", spliced)
	for _, kind := range []string{"room changed", "room inserted", "room deleted", "room id", "agent changed", "agent inserted", "agent deleted", "agent id"} {
		if spliced[kind] == 0 {
			t.Errorf("no %s change spliced over the corpus", kind)
		}
	}
}

// editedAt is the change to doc that edits its block at index (edited) and keeps every other.
func editedAt(t testing.TB, doc *Node, index int) blockChange {
	t.Helper()
	changed := edited(doc.Children[index])
	if changed == nil {
		t.Fatalf("block %d holds no text to edit", index)
	}
	return newBlockChanger(doc, "changed", fmt.Sprintf("block %d edited", index)).keep(index).replace(changed).done()
}

// spannedTable is a table of a one-cell header and rows one-cell rows, its first body cell holding
// text and spanning colspan columns and rowspan rows.
func spannedTable(colspan, rowspan, rows int, text string) *Node {
	cell := func(kind, text string, colspan, rowspan int) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(colspan)), Colwidth: Null[[]float64](), Rowspan: Some(float64(rowspan))}}, Children: []*Node{paragraph(text)}}
	}
	row := func(kind string, cells ...*Node) *Node { return &Node{Type: kind, Children: cells} }
	children := []*Node{row("table_header_row", cell("table_header", "h", 1, 1)), row("table_row", cell("table_cell", text, colspan, rowspan))}
	for range rows - 1 {
		children = append(children, row("table_row", cell("table_cell", "c", 1, 1)))
	}
	return &Node{Type: "table", Children: children}
}

// verbatimShape is a document holding text the renderer writes as it stands that does not read
// back at its place, next to the block an edit changes: one row for each verbatim-text shape.
// roomDeclines says the document's first block opens front matter its own bytes leave open, which
// no splice continues, the room's included (the no-splice rule).
type verbatimShape struct {
	name         string
	doc          *Node
	edited       int
	roomDeclines bool
}

func verbatimShapes(t testing.TB) []verbatimShape {
	t.Helper()
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	link := func(title string) *Node {
		return paragraphOf(textOf("Before "), textOf("the link", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com"), Title: Some(title)}}}), textOf(" after."))
	}
	after := func() *Node { return paragraphOf(textOf("The paragraph after.")) }
	return []verbatimShape{
		{"a first front-matter node with no closing fence that a later rule closes", document(frontmatterOf("---\nx"), after(), &Node{Type: "hr"}, paragraphOf(textOf("Last."))), 1, true},
		{"a first front-matter node with no opener", document(frontmatterOf("- one"), after()), 1, true},
		{"a first front-matter node with text after its closing fence", document(frontmatterOf("---\nx\n---\nmore"), after()), 1, true},
		{"a later front-matter node ---\\n~~~\\n---", document(paragraphOf(textOf("Intro.")), frontmatterOf("---\n~~~\n---"), after()), 2, false},
		{"a front-matter node opening an unterminated <!--", document(paragraphOf(textOf("Intro.")), frontmatterOf("<!--"), after()), 2, false},
		{"an inline html node ~~~", document(paragraphOf(html("~~~")), after()), 1, false},
		{"an inline html node opening an unterminated <!--", document(paragraphOf(html("<!--")), after()), 1, false},
		{"a front-matter node defining [x] before a paragraph holding [x]", document(paragraphOf(textOf("Intro.")), frontmatterOf("[x]: https://example.com"), paragraphOf(textOf("See [x] here."))), 2, false},
		{"a front-matter node holding - one before a bullet list", document(paragraphOf(textOf("Intro.")), frontmatterOf("- one"), bulletList(false, listItem(false, paragraph("two")))), 2, false},
		{"a front-matter node holding [^n]: note before a paragraph holding [^n]", document(paragraphOf(textOf("Intro.")), frontmatterOf("[^n]: note"), paragraphOf(textOf("See [^n] here."))), 2, false},
		{"a code block whose language is ~`", document(codeBlockOf("~`", "x := 1"), after()), 1, false},
		{"a link whose title is a\\n~~~\\nb", document(link("a\n~~~\nb"), after()), 1, false},
		{"a paragraph holding a code span a\\n~~~\\nb", document(paragraphOf(textOf("a\n~~~\nb", Mark{Type: "inlineCode"})), after()), 1, false},
	}
}

// readBackShapes is a document holding each probe value of the narrowed rule that reads back
// at its place, between two plain paragraphs, the last of which an edit changes: the writer rule
// marks the probe's block and the narrowed rule clears it, so the agent edit splices. Among them
// the row `a link whose title is ~note`, a one-line title, which the writer rule alone declined.
func readBackShapes() []verbatimShape {
	var shapes []verbatimShape
	for _, probe := range narrowedReadBackProbes() {
		shapes = append(shapes, verbatimShape{name: probe.what, doc: narrowedMiddle(probe.block), edited: 2})
	}
	return shapes
}

// htmlStartRow is a start of a block of HTML that outlives a blank line (CommonMark's kinds 1 to
// 5, htmlFlowKind): its kind, the value that opens it, and the inlines that
// write it closed in the middle of a line of text, where no line opens a block of HTML.
type htmlStartRow struct {
	kind   int
	open   string
	closed []*Node
}

// htmlBlockStarts is each start of a block of HTML that outlives a blank line, a row of its own:
// an open `<pre>`, `<script>`, `<style>` and `<textarea>` tag (kind 1), an unclosed `<!--` (2),
// `<?` (3), `<!` and an ASCII letter, a DOCTYPE with no closing `>` (4), and `<![CDATA[` (5).
func htmlBlockStarts() []htmlStartRow {
	closedTag := func(tag string) []*Node {
		return []*Node{narrowedHTML("<" + tag + ">"), textOf("x"), narrowedHTML("</" + tag + ">")}
	}
	return []htmlStartRow{
		{1, "<pre>", closedTag("pre")},
		{1, "<script>", closedTag("script")},
		{1, "<style>", closedTag("style")},
		{1, "<textarea>", closedTag("textarea")},
		{2, "<!--", []*Node{narrowedHTML("<!-- c -->")}},
		{3, "<?php", []*Node{narrowedHTML("<?x?>")}},
		{4, "<!DOCTYPE html", []*Node{narrowedHTML("<!DOCTYPE html>")}},
		{5, "<![CDATA[x", []*Node{narrowedHTML("<![CDATA[x]]>")}},
	}
}

// htmlBlockStartRows is the splice decisions of each start of htmlBlockStarts: at the start of a
// paragraph before another paragraph, alone and inside a list item, an edit of the paragraph
// after it declines with the cause `verbatim text`; closed in the middle of a line of text, where
// it reads back alone and with the paragraph after it, the same edit splices.
func htmlBlockStartRows(t testing.TB, add func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow) {
	t.Helper()
	for _, start := range htmlBlockStarts() {
		name := fmt.Sprintf("%s (kind %d)", start.open, start.kind)
		opener := func() *Node { return paragraphOf(narrowedHTML(start.open), textOf(" after.")) }
		alone := narrowedMiddle(opener())
		add("html start "+name+" at the start of a paragraph", alone, editedAt(t, alone, 2), false).cause = wantVerbatimCause
		item := narrowedMiddle(bulletList(false, listItem(false, opener())))
		add("html start "+name+" at the start of a paragraph in a list item", item, editedAt(t, item, 2), false).cause = wantVerbatimCause
		closed := narrowedMiddle(paragraphOf(append(append([]*Node{textOf("Before ")}, start.closed...), textOf(" after."))...))
		add("html start "+name+" closed in the middle of a line", closed, editedAt(t, closed, 2), true)
	}
}

// narrowedLabelRows is the splice decisions of the labels a block's parse defines: a paragraph A
// that renders `[^n]: note` from a footnote reference and text, which defines n though no
// footnote definition node does, and a paragraph B calling n beside a mid-line `<i>x</i>`, which
// the writer rule marks. Read with the labels the blocks' parses define, B's call resolves at
// its place as the whole parse resolves it, so B reads back and an edit of it splices; an edit of
// A that keeps n splices, and one that stops A defining n declines as a footnote label removed;
// the reverse, A spelling no colon and so defining nothing, declines as a label added once A's
// edit writes the colon.
func narrowedLabelRows(t testing.TB, add func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow) {
	t.Helper()
	caller := func() *Node {
		return paragraphOf(textOf("See "), narrowedReference("n"), textOf(" beside "),
			narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" here."))
	}
	defining := func(note string) *Node { return paragraphOf(narrowedReference("n"), textOf(note)) }
	doc := document(defining(": note"), caller(), paragraphOf(textOf("A last paragraph.")))
	add("label case: an edit of the caller", doc, newBlockChanger(doc, "changed", "the caller edited").keep(1).
		replace(paragraphOf(textOf("See "), narrowedReference("n"), textOf(" beside "), narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" here, edited."))).done(), true)
	add("label case: an edit of the definition that keeps n", doc, newBlockChanger(doc, "changed", "the definition edited").
		replace(defining(": note, edited")).done(), true)
	add("label case: an edit that stops the paragraph defining n", doc, newBlockChanger(doc, "changed", "the definition dropped").
		replace(paragraphOf(textOf("No definition any more."))).done(), false).cause = wantLabelCause
	reverse := document(defining(" note"), paragraphOf(textOf("See "), narrowedReference("n"), textOf(" here.")),
		narrowedParagraph(narrowedHTML("<i>")))
	add("label case: an edit that makes the paragraph define n", reverse, newBlockChanger(reverse, "changed", "the colon written").
		replace(defining(": note")).done(), false).cause = wantLabelCause
}

// narrowedPredecessorRows is the splice decisions of the block before an edited, inserted or
// deleted block, whose narrowed flag reads its new follower: a trailing paragraph opening a
// `<pre>`, which the reader refuses, declines an appended paragraph; the same paragraph holding
// the closed `Before <pre>x</pre> after.` reads back alone and with the appended paragraph, and
// splices; a delete between an opening `<pre>` and a paragraph declines; and an in-place
// replacement of a marked block's follower, an insert of a marked block before an unmarked one
// and a delete between a marked block and its new follower splice, each equal to the whole render.
func narrowedPredecessorRows(t testing.TB, add func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow) {
	t.Helper()
	intro := func() *Node { return paragraphOf(textOf("An intro paragraph.")) }
	appended := paragraphOf(textOf("An appended paragraph."))
	open := document(intro(), paragraphOf(narrowedHTML("<pre>"), textOf(" after.")))
	add("predecessor: a paragraph appended after an open <pre>", open, newBlockChanger(open, "inserted", "a paragraph appended").keep(2).insert(appended).done(), false).cause = wantVerbatimCause
	closed := document(intro(), paragraphOf(textOf("Before "), narrowedHTML("<pre>"), textOf("x"), narrowedHTML("</pre>"), textOf(" after.")))
	add("predecessor: a paragraph appended after a closed <pre>", closed, newBlockChanger(closed, "inserted", "a paragraph appended").keep(2).insert(appended).done(), true)
	between := document(paragraphOf(narrowedHTML("<pre>"), textOf(" after.")), paragraphOf(textOf("Between.")), paragraphOf(textOf("A last paragraph.")))
	add("predecessor: a delete between an open <pre> and a paragraph", between, newBlockChanger(between, "deleted", "the middle deleted").keep(1).remove().done(), false).cause = wantVerbatimCause
	marked := document(intro(), narrowedParagraph(narrowedHTML("<i>")), paragraphOf(textOf("The follower.")), paragraphOf(textOf("A last paragraph.")))
	add("predecessor: the follower of a marked block replaced in place", marked, newBlockChanger(marked, "changed", "the follower replaced").keep(2).
		replace(paragraphOf(textOf("The follower, replaced."))).done(), true)
	add("predecessor: the follower of a marked block deleted", marked, newBlockChanger(marked, "deleted", "the follower deleted").keep(2).remove().done(), true)
	add("predecessor: a block inserted after a marked block", marked, newBlockChanger(marked, "inserted", "a paragraph inserted").keep(2).
		insert(paragraphOf(textOf("Inserted."))).done(), true)
	plain := document(intro(), paragraphOf(textOf("Kept and unmarked.")), paragraphOf(textOf("A last paragraph.")))
	add("predecessor: a marked block inserted before an unmarked one", plain, newBlockChanger(plain, "inserted", "a marked paragraph inserted").keep(1).
		insert(paragraphOf(textOf("Before "), narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" after."))).done(), true)
	trailing := document(intro(), narrowedParagraph(narrowedHTML("<i>")))
	add("predecessor: a paragraph appended after a trailing marked block", trailing, newBlockChanger(trailing, "inserted", "a paragraph appended").keep(2).insert(appended).done(), true)
}

// wantVerbatimCause and wantLabelCause are the causes AgentSplice names for verbatim text and for
// a footnote label added or removed or two labels the parser reads as one, as this file spells
// them, so it compiles in a tree that names neither.
const (
	wantVerbatimCause = "verbatim text"
	wantLabelCause    = "a footnote label added or removed"
)

// spliceDecisionRow is one decision the agent edit's splice makes: the change to doc, whether
// it splices, the cause a decline names where the row names one, and on a splice the blocks of the
// new document it renders beyond the changed ones and the ones it never reads.
type spliceDecisionRow struct {
	name     string
	doc      *Node
	change   blockChange
	spliced  bool
	cause    string
	rendered []int
	unread   []int
}

// spliceDecisionRows lists the splice-decision cases, starting with an already-charged table
// edited below the budget.
func spliceDecisionRows(t testing.TB) []spliceDecisionRow {
	t.Helper()
	var rows []spliceDecisionRow
	add := func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow {
		rows = append(rows, spliceDecisionRow{name: name, doc: doc, change: change, spliced: spliced})
		return &rows[len(rows)-1]
	}
	// Spliced.
	charged := document(spannedTable(2, 2, 3, "spans"), paragraph("text"))
	add("already-charged-table", charged, newBlockChanger(charged, "changed", "the table's cell edited").replace(spannedTable(2, 2, 3, "spans, edited")).keep(1).done(), true)
	// tableGrid writes a colspan over at most maxColspan columns, so the first table charges
	// 1,000 x 100 - 1 = 99,999 cells, and the 2-column cell of the second one more: exactly
	// maxSpanCells, with no span cut short.
	exact := document(spannedTable(1000, 100, 100, "spans"), spannedTable(2, 1, 2, "one more"), paragraph("text"), paragraph("more"))
	add("spans-spending-exactly-the-budget", exact, editedAt(t, exact, 2), true)
	nested := parsedTree(t, "- one\n  - two\n    - three\n\nAfter.\n")
	add("a-nested-edit", nested, newBlockChanger(nested, "changed", "the nested item edited").replace(edited(nested.Children[0])).keep(1).done(), true)
	reference := paragraphOf(textOf("See "), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}})
	definitions := document(paragraph("[^b] stays text"), reference, footnoteDefinition("a", paragraph("Note.")))
	add("a-definition-edited-with-its-labels", definitions, newBlockChanger(definitions, "changed", "the definition's text").keep(2).replace(footnoteDefinition("a", paragraph("Note, longer."))).done(), true)
	add("an-edit-beside-a-definition", definitions, editedAt(t, definitions, 0), true).unread = []int{2}
	lists := document(bulletList(false, listItem(false, paragraph("one"))), bulletList(false, listItem(false, paragraph("two"))), bulletList(false, listItem(false, paragraph("three"))), paragraph("p"), bulletList(false, listItem(false, paragraph("four"))))
	ordered := &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("one"))}}
	add("a-list-marker-class-changed", lists, newBlockChanger(lists, "changed", "the first list ordered").replace(ordered).keep(4).done(), true).rendered = []int{1, 2}
	code := document(codeBlockOf(nil, "a\n~~~\n```\nb"), paragraph("After the code."))
	add("after-a-code-block-holding-fences", code, editedAt(t, code, 1), true)
	language := document(codeBlockOf("`\n~~~", "x := 1"), paragraph("The paragraph after."))
	add("after-a-normalized-code-language", language, editedAt(t, language, 1), true)
	front := parsedTree(t, "---\ntitle: x\n---\n\nAfter the front matter.\n")
	if front.Children[0].Type != "frontmatter" {
		t.Fatalf("the closed front matter reads as %s", front.Children[0].Type)
	}
	add("after-a-closed-first-front-matter", front, editedAt(t, front, 1), true)
	// Declined.
	add("a-label-added", definitions, newBlockChanger(definitions, "inserted", "a definition of b inserted").keep(3).insert(footnoteDefinition("b", paragraph("B."))).done(), false)
	add("a-label-removed", definitions, newBlockChanger(definitions, "deleted", "the definition deleted").keep(2).remove().done(), false)
	add("spans-past-the-budget", exact, newBlockChanger(exact, "changed", "a span of one more cell").keep(3).replace(spannedTable(2, 1, 2, "more")).done(), false)
	// The budget's last cell covers the rowspan of the second table's last header-wide row, so
	// the row under it stands one cell wide where the grid is four: the fill of that gap stops
	// at zero, and the whole render is no longer one a splice continues.
	gap := document(spannedTable(1000, 100, 100, "spans"),
		spanTable([][2]int{{1, 1}, {1, 1}, {1, 1}, {1, 1}}, [][2]int{{1, 1}, {1, 1}, {1, 1}, {1, 2}}, [][2]int{{1, 1}}),
		paragraph("text"))
	add("a-gap-fill-the-budget-stops", gap, editedAt(t, gap, 2), false)
	emptyCode := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{emptyCode}}
	blank := document(paragraph("text"), bulletList(false, listItem(true, paragraph("item"), callout)))
	add("a-blank-empty-code-block", blank, editedAt(t, blank, 0), false)
	one := document(paragraph("text"))
	add("fewer-than-two-blocks", one, editedAt(t, one, 0), false)
	ruled := document(&Node{Type: "hr"}, paragraph("text"), bulletList(false, listItem(false, paragraph("item"))))
	add("a-rule-first", ruled, editedAt(t, ruled, 1), false)
	plain := document(paragraph("first"), paragraph("text"), bulletList(false, listItem(false, paragraph("item"))))
	add("a-rule-becoming-first", plain, newBlockChanger(plain, "changed", "the first block a rule").replace(&Node{Type: "hr"}).keep(2).done(), false)
	add("an-insert-before-a-front-matter-first-block", front, newBlockChanger(front, "inserted", "a paragraph first").insert(paragraph("Intro.")).keep(2).done(), false)
	second := document(paragraph("Intro."), frontmatterOf("---\nx\n---"), paragraph("After."))
	add("a-delete-leaving-front-matter-first", second, newBlockChanger(second, "deleted", "the first paragraph deleted").remove().keep(2).done(), false)
	for _, shape := range verbatimShapes(t) {
		add("verbatim: "+shape.name, shape.doc, editedAt(t, shape.doc, shape.edited), false).cause = wantVerbatimCause
	}
	// The narrowed rule: each probe value that reads back at its place
	// splices, with no decline cause; each start of a block of HTML that outlives a blank line
	// declines where a line opens it and splices where it is closed mid-line; the labels a block's
	// parse defines; and the block before an edited, inserted or deleted block.
	for _, shape := range readBackShapes() {
		add("narrowed: "+shape.name, shape.doc, editedAt(t, shape.doc, shape.edited), true)
	}
	htmlBlockStartRows(t, add)
	narrowedLabelRows(t, add)
	narrowedPredecessorRows(t, add)
	return rows
}

// TestSpliceEqualsTheWholeRender checks the answer: spliced, or the caller's whole render where it
// declines, it equals RenderWithLayout of the new document - markdown, layout and offsets - for each
// shape of the corpus and each single-block change, insert and delete, and for every row of
// TestTheSpliceDecidesAsPlanned; and it leaves the layout and offsets it was given as they were.
// It asserts no decision.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestSpliceEqualsTheWholeRender(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	agentSplice := equalityPrimitive(t, editCostProbe(t), "AgentSplice", wholeAgentSplice)
	check := func(t *testing.T, name string, r editCostRendering, change blockChange) bool {
		t.Helper()
		layoutBefore, offsetsBefore := cloneLayout(r.layout), slices.Clone(r.offsets)
		read := func(index int) (*Node, error) { return change.next.Children[index], nil }
		markdown, offsets, layout, ok, _, _ := agentSplice(r.markdown, r.offsets, r.layout, change.runs, read)
		if !reflect.DeepEqual(r.layout, layoutBefore) || !reflect.DeepEqual(r.offsets, offsetsBefore) {
			t.Fatalf("%s: the splice changed the layout or the offsets it was given", name)
		}
		want, wantOffsets, wantLayout, err := RenderWithLayout(change.next)
		if err != nil {
			if ok {
				t.Errorf("%s: spliced a document whose whole render refuses it: %v", name, err)
			}
			return ok
		}
		if !ok {
			valid, err := ValidateDocument(change.next, "the caller's whole render")
			if err == nil {
				markdown, offsets, layout, err = valid.RenderWithLayout()
			}
			if err != nil {
				t.Errorf("%s: the caller's whole render: %v", name, err)
				return ok
			}
		}
		if markdown != want {
			at := 0
			for at < len(markdown) && at < len(want) && markdown[at] == want[at] {
				at++
			}
			t.Errorf("%s: (spliced %v) differs from the whole render at byte %d:\n  got: %q\n whole: %q", name, ok, at, excerpt(markdown, at), excerpt(want, at))
		}
		if !layoutsAlike(t, layout, wantLayout, want, change.next) {
			t.Errorf("%s: (spliced %v) layout %+v; the whole render records %+v", name, ok, layout, wantLayout)
		}
		if !reflect.DeepEqual(offsets, wantOffsets) {
			t.Errorf("%s: (spliced %v) offsets %+v; the whole render answers %+v", name, ok, offsets, wantOffsets)
		}
		return ok
	}
	mint := countingMint("splice")
	shapes, changes, spliced := 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		r := renderingOf(t, shape.tree)
		for _, change := range editCostChanges(t, shape.tree, mint) {
			if check(t, shape.name+": "+change.name, r, change) {
				spliced++
			}
			changes++
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("changes: %d, spliced %d", changes, spliced)
	for _, row := range spliceDecisionRows(t) {
		rememberEqualityTree(row.doc, row.name)
		check(t, "TestTheSpliceDecidesAsPlanned row "+row.name, renderingOf(t, row.doc), row.change)
	}
}

// TestTheSpliceDecidesAsPlanned checks that positive rows splice with exactly the named neighbour
// renders and no reads of blocks marked unread. Negative rows decline, including verbatim text
// with cause "verbatim text". A comparison build whose Layout.Splice declines an already-charged
// table fails the first row.
func TestTheSpliceDecidesAsPlanned(t *testing.T) {
	t.Parallel()
	agentSplice := primitive(t, editCostProbe(t), "AgentSplice", wholeAgentSplice)
	for index, row := range spliceDecisionRows(t) {
		r := renderingOf(t, row.doc)
		reads := map[int]int{}
		read := func(at int) (*Node, error) {
			reads[at]++
			return row.change.next.Children[at], nil
		}
		markdown, offsets, layout, ok, cause, rendered := agentSplice(r.markdown, r.offsets, r.layout, row.change.runs, read)
		if ok != row.spliced {
			if index == 0 {
				failAsExpectedAtBase(t, "c-same-answers", "TestTheSpliceDecidesAsPlanned/"+row.name,
					"%s: spliced %v (cause %q); want spliced %v", row.change.name, ok, cause, row.spliced)
			}
			t.Errorf("%s: %s spliced %v (cause %q); want %v", row.name, row.change.name, ok, cause, row.spliced)
			continue
		}
		if !ok {
			if row.cause != "" && cause != row.cause {
				t.Errorf("%s: declined with the cause %q; want %q", row.name, cause, row.cause)
			}
			continue
		}
		want, wantOffsets, wantLayout, err := RenderWithLayout(row.change.next)
		if err != nil || markdown != want || !layoutsAlike(t, layout, wantLayout, want, row.change.next) || !reflect.DeepEqual(offsets, wantOffsets) {
			t.Errorf("%s: the splice answers %q, %+v, %+v; the whole render %q, %+v, %+v (%v)", row.name, markdown, layout, offsets, want, wantLayout, wantOffsets, err)
			continue
		}
		for _, offset := range offsets {
			if markdown[offset.From:offset.To] != want[offset.From:offset.To] {
				t.Errorf("%s: block %s's range reads %q; the whole render %q", row.name, offset.ID, markdown[offset.From:offset.To], want[offset.From:offset.To])
			}
		}
		if !slices.Equal(rendered, row.rendered) {
			t.Errorf("%s: rendered the neighbours %v beyond the changed blocks; want %v", row.name, rendered, row.rendered)
		}
		for _, unread := range row.unread {
			if reads[unread] > 0 {
				t.Errorf("%s: read block %d %d times; want it read not at all", row.name, unread, reads[unread])
			}
			if slices.Contains(rendered, unread) {
				t.Errorf("%s: rendered block %d; want it rendered not at all", row.name, unread)
			}
		}
	}
}

// TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender checks Layout.Splice as room commits
// call it. It applies the room's structural guards without the agent's verbatim-text decline.
// Each admitted edit beside a verbatim shape must equal an independent whole render, including
// layout and offsets. A first block opening front matter that its bytes leave open permits no
// splice, so those rows require a whole render and mark any unexpected splice as a failure.
//
// Beside them, the room's commits that enter, keep or leave a layout no splice continues
// (roomCommitRows): each declines where the rule says so, and splices, equal to the whole render,
// where it does not.
func TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender(t *testing.T) {
	t.Parallel()
	for _, shape := range verbatimShapes(t) {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			checkRoomCommit(t, "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender/"+shape.name,
				shape.doc, editedAt(t, shape.doc, shape.edited), shape.roomDeclines)
		})
	}
	for _, row := range roomCommitRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkRoomCommit(t, "TestTheRoomSpliceBesideVerbatimTextEqualsTheWholeRender/"+row.name, row.doc, row.change, row.declines)
		})
	}
}

// checkRoomCommit requires the room splice to decline exactly when declines says so.
// Unexpected splices use the EDITCOST-EXPECTED marker; successful splices must equal a whole render.
func checkRoomCommit(t *testing.T, row string, doc *Node, change blockChange, declines bool) {
	t.Helper()
	r := renderingOf(t, doc)
	markdown, offsets, layout, ok := r.layout.Splice(r.markdown, r.offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
	want, wantOffsets, wantLayout, err := RenderWithLayout(change.next)
	if err != nil {
		t.Fatalf("the whole render of the edited document: %v", err)
	}
	if declines {
		if ok {
			failAsExpectedAtBase(t, "c-same-answers", row,
				"Layout.Splice spliced %q, where the document before or after the commit is one no splice continues", r.markdown)
		}
		return
	}
	if !ok {
		t.Fatalf("Layout.Splice declined, where no guard of G0 to G8 names this fixture: %q", r.markdown)
	}
	if markdown != want {
		t.Errorf("the room's splice answers %q; the whole render %q", markdown, want)
	}
	if !layoutsAlike(t, layout, wantLayout, want, change.next) {
		t.Errorf("the room's splice records %+v; the whole render %+v", layout, wantLayout)
	}
	if !reflect.DeepEqual(offsets, wantOffsets) {
		t.Errorf("the room's splice answers offsets %+v; the whole render %+v", offsets, wantOffsets)
	}
}

// roomCommitRow is one room commit of the no-splice rule: the change to doc
// and whether the room's splice declines it.
type roomCommitRow struct {
	name     string
	doc      *Node
	change   blockChange
	declines bool
}

// roomCommitRows is the room's commits that enter, keep or leave a layout no splice continues:
// one whose first block opens front matter its own bytes leave open, or whose blocks' parses
// define two labels that fold to one key. A commit to such a layout declines, as does one that
// makes its first block such front matter, by an insert or by deleting its closer in place; the
// commit that closes it in its own block declines, the old layout being such a one; and the
// commit after it splices. The folded rows reverse the two definitions, which keeps the label
// set, and delete one, which ends the folded state; the commit after that splices again.
func roomCommitRows(t testing.TB) []roomCommitRow {
	t.Helper()
	body := func() *Node { return paragraphOf(textOf("A body paragraph.")) }
	definition := func(label, note string) *Node {
		return paragraphOf(narrowedReference(label), textOf(": "+note))
	}
	unclosed := document(frontmatterOf("---\nx"), definition("n", "one"), &Node{Type: "hr"}, definition("N", "two"))
	plain := document(paragraphOf(textOf("An intro paragraph.")), body())
	closed := document(frontmatterOf("---\nx\n---"), body())
	opened := document(frontmatterOf("---\nx"), body())
	folded := document(narrowedFoldedDefinitions(false), narrowedFoldedCaller())
	single := document(&Node{Type: "blockquote", Children: []*Node{
		paragraphOf(textOf("[^"), textOf("&sect;", Mark{Type: "inlineCode"}), textOf("]: outside")),
	}}, narrowedFoldedCaller())
	return []roomCommitRow{
		{"no splice: a paragraph and a rule inserted beside an unclosed first front matter", unclosed,
			newBlockChanger(unclosed, "inserted", "a paragraph and a rule inserted").keep(1).
				insert(paragraphOf(textOf("An inserted paragraph."))).insert(&Node{Type: "hr"}).done(), true},
		{"no splice: an unclosed front matter inserted first", plain,
			newBlockChanger(plain, "inserted", "front matter inserted first").insert(frontmatterOf("---\nx")).done(), true},
		{"no splice: the closer of the first front matter deleted in place", closed,
			newBlockChanger(closed, "changed", "the closer deleted").replace(frontmatterOf("---\nx")).done(), true},
		{"no splice: the first front matter closed in its own block", opened,
			newBlockChanger(opened, "changed", "the closer written").replace(frontmatterOf("---\nx\n---")).done(), true},
		{"no splice: the commit after the closing one splices", closed, editedAt(t, closed, 1), false},
		{"folded labels: the two definitions reversed", folded,
			newBlockChanger(folded, "changed", "the definitions reversed").replace(narrowedFoldedDefinitions(true)).done(), true},
		{"folded labels: one definition deleted", folded,
			newBlockChanger(folded, "changed", "a definition deleted").replace(single.Children[0]).done(), true},
		{"folded labels: the commit after the folded state ended splices", single,
			newBlockChanger(single, "changed", "the caller edited").keep(1).replace(edited(single.Children[1])).done(), false},
	}
}

// shortRowTable is a table of a header of width cells over rows rows of one cell each, which the
// parser pads to the header's width reading the table's rendering: (width-1) cells for each row,
// spanless and as written.
func shortRowTable(width, rows int) *Node {
	header := make([][2]int, width)
	for index := range header {
		header[index] = [2]int{1, 1}
	}
	spans := [][][2]int{header}
	for range rows {
		spans = append(spans, [][2]int{{1, 1}})
	}
	return spanTable(spans...)
}

// TestLayoutReadBackPaddingIsTheParsersCount checks, for each top-level block, that the cells the
// parser pads reading that block's spanless rendering and the cells it pads reading its ordinary
// one are the counts the layout keeps, and their sums are the cells it pads reading the whole
// document's two renderings; over the corpus and over tables with colspans, rowspans, short rows
// and rows wider than their header, each at the top level and inside a list item, a quote and a
// typed block.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestLayoutReadBackPaddingIsTheParsersCount(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	padding := equalityPrimitive(t, editCostProbe(t), "ReadBackPadding", wholeReadBackPadding)
	check := func(t *testing.T, name string, doc *Node) {
		t.Helper()
		r := renderingOf(t, doc)
		spanless, written := padding(doc, r.layout)
		if len(spanless) != len(doc.Children) || len(written) != len(doc.Children) {
			t.Fatalf("%s: the layout keeps %d spanless and %d written counts; the document holds %d blocks", name, len(spanless), len(written), len(doc.Children))
		}
		sums, read := [2]int{}, true
		for index, block := range doc.Children {
			wantSpanless, wantWritten := blockReadBackPadding(block)
			if spanless[index] != wantSpanless || written[index] != wantWritten {
				t.Errorf("%s: block %d pads %d cells spanless and %d as written; the parser reading that block's renderings pads %d and %d", name, index, spanless[index], written[index], wantSpanless, wantWritten)
			}
			read = read && wantSpanless >= 0 && wantWritten >= 0
			sums[0] += max(wantSpanless, 0)
			sums[1] += max(wantWritten, 0)
		}
		// A parse stops counting at the cell that passes its budget, so the blocks' sum is the
		// whole document's count only where every block renders and the sum is within one
		// read-back's budget.
		for at, spanCells := range [2]int{0, maxSpanCells} {
			if !read || sums[at] > maxSpanCells {
				continue
			}
			if whole := renderingPadding(doc, spanCells); whole != sums[at] {
				t.Errorf("%s: the blocks pad %d cells together (the spans written with %d cells); the parser reading the whole document's rendering pads %d", name, sums[at], spanCells, whole)
			}
		}
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		check(t, shape.name, shape.tree)
		shapes++
	}
	t.Logf("shapes: %d", shapes)

	cells := func(count int) [][2]int {
		row := make([][2]int, count)
		for index := range row {
			row[index] = [2]int{1, 1}
		}
		return row
	}
	for _, table := range []struct {
		name  string
		table *Node
	}{
		{"a table of colspans and rowspans", spannedTable(3, 2, 4, "spans")},
		{"a table of short rows", spanTable(cells(4), cells(1), cells(2))},
		{"a table whose row is wider than its header", spanTable(cells(2), cells(5))},
		{"a table whose header cell spans it", spanTable([][2]int{{4, 1}}, cells(1), cells(1))},
	} {
		for _, holder := range []struct {
			name string
			hold func(table *Node) *Node
		}{
			{"at the top level", func(table *Node) *Node { return table }},
			{"in a list item", func(table *Node) *Node { return bulletList(false, listItem(false, paragraph("item"), table)) }},
			{"in a quote", func(table *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{table}} }},
			{"in a typed block", func(table *Node) *Node {
				return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: []*Node{table}}
			}},
		} {
			name := table.name + " " + holder.name
			t.Run(name, func(t *testing.T) {
				equalityParallel(t)
				check(t, name, document(paragraphOf(textOf("Intro.")), holder.hold(cloneNode(table.table)), paragraphOf(textOf("After."))))
			})
		}
	}
}

// corpusWrites is the writes the read-back tests make of a document: its first block that holds
// text edited, its first block deleted where it holds more than one, and a paragraph appended.
func corpusWrites(t testing.TB, doc *Node) []blockChange {
	t.Helper()
	var changes []blockChange
	for index, block := range doc.Children {
		if changed := edited(block); changed != nil {
			changes = append(changes, newBlockChanger(doc, "changed", fmt.Sprintf("block %d edited", index)).keep(index).replace(changed).done())
			break
		}
	}
	if len(doc.Children) > 1 {
		changes = append(changes, newBlockChanger(doc, "deleted", "block 0 deleted").remove().done())
	}
	return append(changes, newBlockChanger(doc, "inserted", "a paragraph appended").keep(len(doc.Children)).insert(paragraphOf(textOf("New."))).done())
}

// identified is doc with a block id on every block it leaves unnamed, so a misread of the before
// document is known again in the after one by its block's id (newMisread).
func identified(doc *Node) *Node {
	EnsureBlockIDs(doc)
	return doc
}

// misreadRow is one write the read-back verdict judges: its starting document, change,
// expected refusal and the work the whole check performs.
type misreadRow struct {
	name   string
	before *Node
	change blockChange
	// verdict is a required refusal phrase, or "" when the write must be stored.
	verdict string
	// checks is how many times the write enters the whole read-back check and renders how many
	// whole documents it renders there, which TestTheReadBackRendersNoWholeDocument counts; -1
	// where the row asserts neither.
	checks, renders int
}

// misreadVerdictRows is the writes TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict judges,
// whose whole work TestTheReadBackRendersNoWholeDocument counts: the three verdicts of
// readback_test.go's budget test, short-rowed tables crossing the read-back's budget together, a
// stale misread and a new one in the block that holds it, an attribute that already drifted, a
// nested container, a footnote, the budget met exactly and passed by one cell beside a paragraph
// edit, and the list replacement of docs' edits_test.go beside a block that does not read back.
func misreadVerdictRows(t testing.TB) []misreadRow {
	t.Helper()
	var rows []misreadRow
	add := func(name string, before *Node, change blockChange, verdict string, checks, renders int) {
		rows = append(rows, misreadRow{name: name, before: before, change: change, verdict: verdict, checks: checks, renders: renders})
	}
	appended := func(doc, block *Node, name string) blockChange {
		return newBlockChanger(doc, "inserted", name).keep(len(doc.Children)).insert(block).done()
	}

	spanned := documentBesideSpannedTable(100, 60)
	add("a paragraph beside a table spanning 5,940 cells", spanned, appended(spanned, paragraphOf(textOf("New.")), "a paragraph appended"), "", 0, 0)
	add("a short-rowed table beside a table spanning 5,940 cells", spanned, appended(spanned, shortRowTable(2, 1), "a short-rowed table appended"), "reads back otherwise", 1, 2)
	past := documentBesideSpannedTable(1000, 101)
	add("a paragraph beside a table spanning 100,899 cells", past, appended(past, paragraphOf(textOf("New.")), "a paragraph appended"), "limit 100000", 1, 2)

	crossing := identified(document(paragraphOf(textOf("Intro.")), shortRowTable(101, 400), shortRowTable(101, 400), shortRowTable(101, 400)))
	add("three short-rowed tables crossing 100,000 cells together, one of them edited", crossing, editedAt(t, crossing, 1), "limit 100000", 1, 2)

	// A front-matter node that is not the document's first block reads back as a rule, so the
	// before document already holds a misread; a short-rowed table written into that same block,
	// under its id, reads back otherwise in another way, which the write is answerable for.
	stale := identified(document(paragraphOf(textOf("Intro.")), frontmatterOf("---\nx\n---"), paragraphOf(textOf("After."))))
	if RefuseMisreadDocument(stale) == nil {
		t.Fatal("the document beside the stale misread reads back as written; the rows need a block that reads back otherwise")
	}
	newMisread := shortRowTable(2, 1)
	newMisread.SetID(stale.Children[1].ID())
	add("a stale misread beside the write", stale, editedAt(t, stale, 0), "", 1, 2)
	add("a new misread in the block that holds a stale one", stale,
		newBlockChanger(stale, "changed", "a short-rowed table written into the misreading block").keep(1).replace(newMisread).done(), "reads back otherwise", 1, 2)

	// The second column is written right-aligned, so the cell that holds no alignment of its own
	// reads back with the column's: an attribute the before document already gives back otherwise.
	drifted := identified(parsedTree(t, "| a | b |\n| :--- | ---: |\n| x | y |\n\nAfter.\n"))
	cell := drifted.Children[0].Children[1].Children[1]
	core := attrsOf[TableCellAttrs](cell.Attrs.Core)
	core.Alignment = Null[string]()
	cell.Attrs.Core = core
	add("an attribute that already drifted elsewhere", drifted, editedAt(t, drifted, 1), "", -1, -1)

	nested := identified(parsedTree(t, "> - one\n>   - two\n\nAfter.\n"))
	add("a nested container", nested, editedAt(t, nested, 0), "", 0, 0)
	footnote := identified(parsedTree(t, "Text[^a]\n\n[^a]: Note.\n"))
	add("a footnote", footnote, editedAt(t, footnote, 0), "", 0, 0)

	exact := identified(document(paragraphOf(textOf("Intro.")), shortRowTable(101, 1000)))
	add("untouched short rows needing exactly 100,000 padding cells beside a paragraph edit", exact, editedAt(t, exact, 0), "", 0, 0)
	over := identified(document(paragraphOf(textOf("Intro.")), shortRowTable(101, 1000), shortRowTable(2, 1)))
	add("untouched short rows needing one cell past 100,000 beside a paragraph edit, a refusal caused outside the target", over, editedAt(t, over, 0), "limit 100000", 1, 2)
	// The cells that cross the budget are the write's own: the before document's blocks pad
	// 60,000 cells, within a read-back's budget, and the table the write appends pads 50,000
	// more, so the kept blocks' sum and the touched block's each stand apart in what the blocks
	// answer for.
	within := identified(document(paragraphOf(textOf("Intro.")), shortRowTable(101, 600)))
	add("a short-rowed table written past the budget beside untouched rows within it", within,
		appended(within, shortRowTable(101, 500), "a short-rowed table appended"), "limit 100000", 1, 2)

	looseList := parsedTree(t, "- foo one bar\n- two\n").Children[0]
	replacement := parsedTree(t, "- foo\n\n  - a\n  - b\n\n  bar\n- two\n").Children[0]
	replaced := func(doc *Node) blockChange {
		return newBlockChanger(doc, "changed", "the list replaced").replace(cloneNode(replacement)).done()
	}
	unreadable := parsedTree(t, "2. [^N]:\n       12. *\n       --\n").Children[0]
	besideUnreadable := identified(document(cloneNode(looseList), cloneNode(unreadable), paragraphOf(textOf("After."))))
	add("the list replacement beside a block whose read-back fails with a schema error that is not table padding", besideUnreadable, replaced(besideUnreadable), "", 0, 0)
	besidePadding := identified(document(cloneNode(looseList), shortRowTable(101, 1000), shortRowTable(2, 1), paragraphOf(textOf("After."))))
	add("the list replacement beside a block whose read-back fails on table padding", besidePadding, replaced(besidePadding), "limit 100000", 1, 2)

	unreadableBesidePadding := identified(document(cloneNode(unreadable), shortRowTable(101, 1000), shortRowTable(2, 1), paragraphOf(textOf("After."))))
	add("the unreadable list beside untouched short rows one cell past 100,000, with a third block edited", unreadableBesidePadding, editedAt(t, unreadableBesidePadding, 3), "limit 100000", 1, 2)
	deep := paragraphOf(textOf("deep"))
	for range 101 {
		deep = &Node{Type: "blockquote", Children: []*Node{deep}}
	}
	deepBesidePadding := identified(document(deep, shortRowTable(101, 1000), shortRowTable(2, 1), paragraphOf(textOf("After."))))
	add("a 101-deep quote beside untouched short rows one cell past 100,000, with a third block edited", deepBesidePadding, editedAt(t, deepBesidePadding, 3), "", -1, -1)
	// A literal HTML value can emit tables the node-level table walk cannot see. The
	// layout's parse still records their padding; the verdict must apply the document's
	// read-back budget to those records, including an untouched follower's share.
	literalTable := func(width, rows int) string {
		return "|" + strings.Repeat(" h |", width) + "\n|" + strings.Repeat(" - |", width) + "\n" + strings.TrimSuffix(strings.Repeat("| b |\n", rows), "\n")
	}
	belowLiteral := literalTable(1000, 100) + "\n\n" + literalTable(100, 1)
	exactLiteral := belowLiteral + "\n\n" + literalTable(2, 1)
	overLiteral := exactLiteral + "\n\n" + literalTable(2, 1)
	for _, place := range narrowedPlaces() {
		if place.last || !place.admits(narrowedWriter{inline: false}) {
			continue
		}
		for _, bound := range []struct {
			name, markdown, refusal string
			checks, renders         int
		}{
			{"99,999 cells", belowLiteral, "", 1, 2},
			{"100,000 cells", exactLiteral, "", 1, 2},
			{"100,001 cells", overLiteral, "limit 100000", 1, 2},
		} {
			doc := document()
			if !place.first {
				doc.Children = append(doc.Children, paragraph("An intro paragraph."))
			}
			doc.Children = append(doc.Children, place.hold(paragraph("An ordinary paragraph.")), readingRefusalFixture(bound.markdown))
			identified(doc)
			add("literal table padding "+bound.name+" after "+place.name, doc, editedAt(t, doc, 0), bound.refusal, bound.checks, bound.renders)
		}
	}
	isolated := identified(document(paragraph("An ordinary paragraph."), readingRefusalFixture(literalTable(1001, 101))))
	add("an ordinary paragraph beside the literal 101,000-cell refusal", isolated, editedAt(t, isolated, 0), "limit 100000", 1, 2)
	return rows
}

// TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict holds the touched-block verdict and its
// refusal text to RefuseMisreadWrite over whole documents, for every corpus shape and every
// row of misreadVerdictRows.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	verdict := equalityPrimitive(t, editCostProbe(t), "MisreadVerdict", wholeMisreadVerdict)
	check := func(t *testing.T, name string, before *Node, change blockChange) error {
		t.Helper()
		r := renderingOf(t, before)
		want := RefuseMisreadWrite(before, change.next)
		if got := verdict(before, r.layout, change.next, change.runs); !sameRefusal(got, want) || reflect.TypeOf(got) != reflect.TypeOf(want) {
			t.Errorf("%s: the touched blocks' verdict is %T %v; the whole one %T %v", name, got, got, want, want)
		}
		return want
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		for _, change := range corpusWrites(t, shape.tree) {
			_ = check(t, shape.name+": "+change.name, shape.tree, change)
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	for _, row := range misreadVerdictRows(t) {
		t.Run(row.name, func(t *testing.T) {
			equalityParallel(t)
			want := check(t, row.name, row.before, row.change)
			switch {
			case row.verdict == "" && want != nil:
				t.Errorf("the whole verdict refuses the write: %v; want the write stored", want)
			case row.verdict != "" && (want == nil || !strings.Contains(want.Error(), row.verdict)):
				t.Errorf("the whole verdict is %v; want a refusal holding %q", want, row.verdict)
			}
		})
	}
}

// hardBreakDocument is blocks paragraphs of breaks hard breaks each, which the parser counts two
// nodes for while it reads them: a document that passes the parser's node guard yet reads back.
func hardBreakDocument(blocks, breaks int) *Node {
	paragraphs := make([]*Node, blocks)
	for index := range paragraphs {
		inline := []*Node{textOf("a")}
		for range breaks {
			inline = append(inline, &Node{Type: "hardbreak"}, textOf("a"))
		}
		paragraphs[index] = paragraphOf(inline...)
	}
	return document(paragraphs...)
}

// TestTheBlocksDecideReadBackAsTheWholeDocument holds the read-back the blocks decide: the
// untouched blocks' readsBack with the touched blocks' read-back answers ReadBack of the whole
// document, and AgreeWithReadBack over the touched blocks gives the whole one's tree, for every
// shape of the corpus and for the shapes of readback_test.go beside other blocks, a document whose
// summed padding passes the read-back's budget with no block passing it alone, a document whose
// node count passes the growth guard, and a list replacement beside two tables whose written spans
// pass the budget together.
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheBlocksDecideReadBackAsTheWholeDocument(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	readsBack := equalityPrimitive(t, probe, "ReadsBack", wholeReadsBack)
	agree := equalityPrimitive(t, probe, "AgreeWithReadBack", wholeAgreeWithReadBack)
	check := func(t *testing.T, name string, before *Node, change blockChange) {
		t.Helper()
		r := renderingOf(t, before)
		_, err := ReadBack(change.next)
		want := err == nil
		if got := readsBack(before, r.layout, change.next, change.runs); got != want {
			t.Errorf("%s: the blocks decide the write reads back %v; ReadBack of the whole document %v (%v)", name, got, want, err)
		}
		touched := touchedBlocks(change)
		if len(touched) == 0 {
			return
		}
		first, last := touched[0], touched[len(touched)-1]
		for _, halves := range []bool{false, true} {
			whole := CurrentSchemaContext().AgreeWithReadBack(before, change.next, first, last, halves)
			if got := agree(before, r.layout, change.next, first, last, halves); !sameTree(got, whole) {
				t.Errorf("%s: AgreeWithReadBack over blocks %d to %d (halves %v) gives\n%s\nthe whole one\n%s", name, first, last, halves, readerDump(got), readerDump(whole))
			}
		}
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		for _, change := range corpusWrites(t, shape.tree) {
			check(t, shape.name+": "+change.name, shape.tree, change)
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)

	spanning := func() *Node {
		rows := [][][2]int{{{1000, 1}}}
		for range 51 {
			rows = append(rows, [][2]int{{1, 1}})
		}
		return spanTable(rows...)
	}
	looseList := parsedTree(t, "- foo one bar\n- two\n").Children[0]
	replacement := parsedTree(t, "- foo\n\n  - a\n  - b\n\n  bar\n- two\n").Children[0]
	unreadable := parsedTree(t, "2. [^N]:\n       12. *\n       --\n").Children[0]
	for _, row := range []struct {
		name   string
		before *Node
		change func(doc *Node) blockChange
	}{
		{"a block whose rendering reads back otherwise beside other blocks",
			identified(document(paragraphOf(textOf("Intro.")), parsedTree(t, "> [^n]: -\n> -\n").Children[0], paragraphOf(textOf("After.")))),
			func(doc *Node) blockChange { return editedAt(t, doc, 0) }},
		{"a block whose rendering no reader reads beside other blocks",
			identified(document(paragraphOf(textOf("Intro.")), cloneNode(unreadable), paragraphOf(textOf("After.")))),
			func(doc *Node) blockChange { return editedAt(t, doc, 0) }},
		// The write itself puts the block no reader reads there, so the verdict rests on the
		// read-back of a block the change touched, which the untouched blocks' answers do not
		// hold.
		{"the write puts a block whose rendering no reader reads beside other blocks",
			identified(document(paragraphOf(textOf("Intro.")), paragraphOf(textOf("Middle.")), paragraphOf(textOf("After.")))),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the unreadable list written into the second block").keep(1).replace(cloneNode(unreadable)).done()
			}},
		{"a summed padding past the read-back's budget with no block passing it alone",
			identified(document(paragraphOf(textOf("Intro.")), shortRowTable(101, 400), shortRowTable(101, 400), shortRowTable(101, 400))),
			func(doc *Node) blockChange { return editedAt(t, doc, 0) }},
		{"a node count past the growth guard, which reads back",
			identified(hardBreakDocument(4, 20_000)),
			func(doc *Node) blockChange { return editedAt(t, doc, 0) }},
		{"a list replacement beside two tables whose written spans pass the budget together",
			identified(document(cloneNode(looseList), spanning(), spanning())),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the list replaced").replace(cloneNode(replacement)).done()
			}},
		// A replacement that leaves the document one block longer: the window the write touched
		// stands at one pair of indexes in the new document and at another in the old one, which
		// the layout records, and the block no reader reads stands outside the window in the old
		// document and inside it in the new.
		{"a block replacement that adds a block, beside a block whose rendering no reader reads",
			identified(document(cloneNode(looseList), cloneNode(unreadable), paragraphOf(textOf("After.")))),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the list replaced and a paragraph inserted after it").
					replace(cloneNode(replacement)).insert(paragraphOf(textOf("New."))).done()
			}},
		// A replacement that leaves it one block shorter, dropping the block no reader reads:
		// what is left reads back, as the whole document's read-back reads it.
		{"a block replacement that drops the block whose rendering no reader reads",
			identified(document(cloneNode(looseList), cloneNode(unreadable), paragraphOf(textOf("After.")))),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the list replaced and the next block deleted").
					replace(cloneNode(replacement)).remove().done()
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			equalityParallel(t)
			check(t, row.name, row.before, row.change(row.before))
		})
	}
}

// editCostResolver resolves what the mention rows write: every issue key names an issue, the
// document's own question blocks answer a `#id`, and no id is written short.
type editCostResolver struct {
	questions map[string]text.Ref
}

func (r editCostResolver) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = true
	}
	return found, nil
}

func (r editCostResolver) Questions() (map[string]text.Ref, error) { return r.questions, nil }

func (r editCostResolver) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

// questionResolver is the resolver of the document markdown is: each question block it declares
// answers a `#id` of its own.
func questionResolver(markdown string) editCostResolver {
	questions := map[string]text.Ref{}
	for _, block := range QuestionBlocks(markdown) {
		questions[block.ID] = text.Ref{Kind: "ask", ID: block.ID}
	}
	return editCostResolver{questions: questions}
}

// mentionCarryRow is one document whose rendering carries a code context from a top-level block
// into the one after it, and a write to it: a fence a front-matter node opens runs on until a
// later line closes it, so the scan reads the blocks under it as code wherever the parser reads
// that node. inCode is whether the document's reference is in code before the write, and
// inCodeNext whether it is after it; declares is the id of the ask block QuestionBlocks declares
// before and after the write, "" where the row holds none.
type mentionCarryRow struct {
	name               string
	doc                *Node
	change             func(doc *Node) blockChange
	inCode, inCodeNext bool
	declares           string
}

// mentionCarryRows is those documents: a write beside a node the parser reads as closed front
// matter whose tilde fence the scan carries on, a write that closes a fence the scan held open,
// a write that opens one the scan then carries on, and the writes beside, into and out of a
// closed first front matter holding a tilde fence before an ask block, which the two readers
// read apart.
func mentionCarryRows(t testing.TB) []mentionCarryRow {
	t.Helper()
	ask := func() *Node { return parsedTree(t, ":::ask{#q4}\nWhich day?\n:::\n").Children[0] }
	reference := func() *Node { return paragraphOf(textOf("See dispatch://ACME-4 here.")) }
	return []mentionCarryRow{
		// The parser reads the first row's node as closed front matter; the mention scan, which
		// parses no block, carries its tilde fence through into the blocks after it.
		{"a write beside a closed front-matter node holding a tilde fence",
			document(frontmatterOf("---\n~~~\n---"), paragraphOf(textOf("See dispatch://ACME-1 here."))),
			func(doc *Node) blockChange { return editedAt(t, doc, 1) }, true, true, ""},
		{"a write that closes a fence the scan held open",
			document(frontmatterOf("~~~"), paragraphOf(textOf("See dispatch://ACME-2 here."))),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the fence closed").replace(frontmatterOf("~~~\n~~~")).done()
			}, true, false, ""},
		{"a write that opens a fence the scan carries on",
			document(frontmatterOf("~~~\n~~~"), paragraphOf(textOf("See dispatch://ACME-3 here."))),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the fence opened").replace(frontmatterOf("~~~")).done()
			}, false, true, ""},
		// The two readers read a closed first front matter apart: the mention scan carries the
		// tilde fence of `---\n~~~\n---` on, so the reference after it is in code, while the
		// question reader reads no line of front matter as markdown and declares the ask block
		// after it. Each block's own reader starts it from that reader's own state.
		{"a write beside a closed first front matter holding a tilde fence, before an ask block",
			document(frontmatterOf("---\n~~~\n---"), reference(), ask()),
			func(doc *Node) blockChange { return editedAt(t, doc, 1) }, true, true, "q4"},
		{"a write that adds the tilde line to the closed first front matter, before an ask block",
			document(frontmatterOf("---\nx\n---"), reference(), ask()),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the tilde line added").replace(frontmatterOf("---\n~~~\n---")).done()
			}, false, true, "q4"},
		{"a write that removes the tilde line from the closed first front matter, before an ask block",
			document(frontmatterOf("---\n~~~\n---"), reference(), ask()),
			func(doc *Node) blockChange {
				return newBlockChanger(doc, "changed", "the tilde line removed").replace(frontmatterOf("---\nx\n---")).done()
			}, true, false, "q4"},
	}
}

// TestTheBlocksMentionsEqualTheWholeScan holds the layout's per-block reads: the union of each
// block's mention candidates, their offsets mapped to the document, equals mentions.Mentions over the
// whole markdown, and the blocks' question blocks equal QuestionBlocks' answer; over the corpus and
// over rows whose reference sits in inline code, in a fenced code block, across a hard break and
// beside a paragraph break on either side, a question block after front matter, and the writes
// that carry a fence from one block into the next or stop carrying it (mentionCarryRows).
//
//nolint:paralleltest // equalityParallel calls t.Parallel() unless PMDOC_EQUALITY_FREEZE_OUT freezes the fixtures serially.
func TestTheBlocksMentionsEqualTheWholeScan(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityParallel(t)
	probe := editCostProbe(t)
	blockMentions := equalityPrimitive(t, probe, "BlockMentions", wholeBlockMentions)
	questionBlocks := equalityPrimitive(t, probe, "BlockQuestionBlocks", wholeBlockQuestionBlocks)
	origins := text.NewOrigins("https://dispatch.example.com")
	check := func(t *testing.T, name string, r editCostRendering) []text.Located {
		t.Helper()
		resolver := questionResolver(r.markdown)
		want, wantErr := mentions.Mentions(r.markdown, origins, resolver)
		got, err := blockMentions(r.markdown, r.layout, origins, resolver)
		switch {
		case !sameError(err, wantErr):
			t.Errorf("%s: the blocks' mentions: %v; the whole scan: %v", name, err, wantErr)
		case !reflect.DeepEqual(got, want):
			t.Errorf("%s: the blocks' mentions are\n%+v\nthe whole scan's\n%+v", name, got, want)
		}
		if gotBlocks, wantBlocks := questionBlocks(r.markdown, r.layout), QuestionBlocks(r.markdown); !slices.Equal(gotBlocks, wantBlocks) {
			t.Errorf("%s: the blocks declare the question blocks %+v; the whole scan %+v", name, gotBlocks, wantBlocks)
		}
		return want
	}
	shapes, mentioned := 0, 0
	for _, shape := range editCostCorpus(t) {
		if found := check(t, shape.name, renderingOf(t, shape.tree)); len(found) > 0 {
			mentioned++
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("shapes whose markdown holds a reference: %d", mentioned)

	for _, row := range []struct {
		name string
		doc  *Node
	}{
		{"a reference in inline code", document(paragraphOf(textOf("See "), textOf("dispatch://ACME-1", Mark{Type: "inlineCode"}), textOf(" there.")), paragraphOf(textOf("And dispatch://ACME-2.")))},
		{"a reference in a fenced code block", document(paragraphOf(textOf("Intro.")), codeBlockOf(nil, "see dispatch://ACME-3\n"), paragraphOf(textOf("After dispatch://ACME-4.")))},
		{"a reference across a hard break", document(paragraphOf(textOf("dispatch://ACME-"), &Node{Type: "hardbreak"}, textOf("5 and dispatch://ACME-6")))},
		{"a reference beside a paragraph break on either side", document(paragraphOf(textOf("Ends with dispatch://ACME-7")), paragraphOf(textOf("dispatch://ACME-8 opens it")))},
		{"a question block after front matter", parsedTree(t, "---\ntitle: x\n---\n\n:::ask{#q1}\nQuestion?\n:::\n\nSee #q1 and ACME-9.\n")},
	} {
		t.Run(row.name, func(t *testing.T) {
			equalityParallel(t)
			if found := check(t, row.name, renderingOf(t, row.doc)); len(found) == 0 {
				t.Fatal("the whole scan finds no reference, so the row holds nothing to compare")
			}
		})
	}
	for _, row := range mentionCarryRows(t) {
		t.Run(row.name, func(t *testing.T) {
			equalityParallel(t)
			doc := identified(row.doc)
			r := renderingOf(t, doc)
			before := check(t, row.name+", before the write", r)
			next, ok := renderingAfter(t, r, row.change(doc))
			if !ok {
				t.Fatal("the written document does not render")
			}
			after := check(t, row.name+", after the write", next)
			if len(before) != 1 || len(after) != 1 {
				t.Fatalf("the whole scan finds %d references before the write and %d after; want one of each", len(before), len(after))
			}
			if before[0].InCode != row.inCode || after[0].InCode != row.inCodeNext {
				t.Errorf("the whole scan reads the reference in code %v before the write and %v after; want %v and %v", before[0].InCode, after[0].InCode, row.inCode, row.inCodeNext)
			}
			if row.declares != "" {
				for when, markdown := range map[string]string{"before": r.markdown, "after": next.markdown} {
					if declared := QuestionBlocks(markdown); len(declared) != 1 || declared[0].ID != row.declares {
						t.Errorf("the whole question read declares %+v %s the write; want the ask block %s alone", declared, when, row.declares)
					}
				}
			}
		})
	}
}

// TestTheScannedBlocksEqualTheWholeScan holds the scan a version's index makes of the blocks a
// write derived: for a range of top-level blocks, MentionsIn and
// QuestionBlocksIn answer exactly what mentions.Mentions and QuestionBlocks of the whole markdown
// answer in the bytes of the blocks they read, at their offsets there; the blocks of a document
// read one at a time, and in two halves, give the whole scan's answer again; the scan of a
// layout recorded with its own markdown stops at the block it was asked for; and it goes on past
// that block where a block leaves it in another state than the record of the block after it
// holds. Over the corpus, the carry rows before and after their write, and a layout whose
// records are another rendering's. Both scanned-block methods are required probe methods.
func TestTheScannedBlocksEqualTheWholeScan(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	mentionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error)](t, probe, "BlockMentionsIn")
	questionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int)](t, probe, "BlockQuestionBlocksIn")
	origins := text.NewOrigins("https://dispatch.example.com")
	check := func(t *testing.T, name string, r editCostRendering) {
		t.Helper()
		resolver := questionResolver(r.markdown)
		whole, err := mentions.Mentions(r.markdown, origins, resolver)
		if err != nil {
			t.Fatalf("%s: the whole scan: %v", name, err)
		}
		wholeQuestions := QuestionBlocks(r.markdown)
		blocks := len(r.layout.ends)
		// one holds the scan of blocks first to last to the whole scan's answer in the bytes it
		// read, and answers what it read.
		one := func(first, last int) ([]text.Located, []QuestionBlock) {
			got, scanned, err := mentionsIn(r.markdown, r.layout, first, last, origins, resolver)
			if err != nil {
				t.Fatalf("%s: the mentions of blocks %d to %d: %v", name, first, last, err)
			}
			if scanned != last {
				t.Fatalf("%s: the scan of blocks %d to %d read up to block %d; want block %d, since the layout's records are its own markdown's", name, first, last, scanned, last)
			}
			want := []text.Located{}
			from, to := r.layout.start(first), int(r.layout.ends[last])
			for _, mention := range whole {
				if mention.Offset >= from && mention.Offset < to {
					want = append(want, mention)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: blocks %d to %d hold the mentions\n%+v\nthe whole scan reads there\n%+v", name, first, last, got, want)
			}
			declared, read := questionsIn(r.markdown, r.layout, first, last)
			if read != scanned {
				t.Errorf("%s: the question blocks of blocks %d to %d were read up to block %d; the mentions up to block %d", name, first, last, read, scanned)
			}
			return got, declared
		}
		// The ranges of a partition of the document together hold what the whole scan holds:
		// every block by itself, and the document in two halves.
		for _, partition := range [][][2]int{singleBlockRanges(blocks), halfBlockRanges(blocks)} {
			var located []text.Located
			var questions []QuestionBlock
			for _, part := range partition {
				found, declared := one(part[0], part[1])
				located = append(located, found...)
				questions = append(questions, declared...)
			}
			if !slices.Equal(located, whole) {
				t.Errorf("%s: the ranges %v hold the mentions\n%+v\nthe whole scan\n%+v", name, partition, located, whole)
			}
			if first := firstOfEachQuestion(questions); !slices.Equal(first, wholeQuestions) {
				t.Errorf("%s: the ranges %v declare the question blocks %+v; the whole scan %+v", name, partition, first, wholeQuestions)
			}
		}
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		check(t, shape.name, renderingOf(t, shape.tree))
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	for _, row := range mentionCarryRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := identified(row.doc)
			r := renderingOf(t, doc)
			check(t, row.name+", before the write", r)
			next, ok := renderingAfter(t, r, row.change(doc))
			if !ok {
				t.Fatal("the written document does not render")
			}
			check(t, row.name+", after the write", next)
		})
	}
	// A layout whose records are another rendering's, of the same bytes: a front-matter node
	// that leaves a fence open stands where one that closed it stood, so the scan of the first
	// block ends in a state the record of the block after it does not hold, and goes on into
	// that block - whose reference the whole scan reads in code.
	t.Run("a block the scan no longer stands at the recorded state of", func(t *testing.T) {
		t.Parallel()
		reference := paragraphOf(textOf("See dispatch://ACME-4 here."))
		stale := renderingOf(t, document(frontmatterOf("~~~\n~~~"), cloneNode(reference)))
		live := renderingOf(t, document(frontmatterOf("~~~\nxxx"), cloneNode(reference)))
		if !slices.Equal(stale.layout.ends, live.layout.ends) {
			t.Fatalf("the two renderings do not end their blocks alike: %q and %q", stale.markdown, live.markdown)
		}
		resolver := questionResolver(live.markdown)
		whole, err := mentions.Mentions(live.markdown, origins, resolver)
		if err != nil || len(whole) != 1 || !whole[0].InCode {
			t.Fatalf("the whole scan of %q reads %+v (%v); want one reference, in code", live.markdown, whole, err)
		}
		got, scanned, err := mentionsIn(live.markdown, stale.layout, 0, 0, origins, resolver)
		if err != nil {
			t.Fatalf("the mentions of block 0: %v", err)
		}
		if scanned != 1 {
			t.Errorf("the scan of block 0 read up to block %d; want block 1, whose recorded state it no longer stands at", scanned)
		}
		if !slices.Equal(got, whole) {
			t.Errorf("the scan reads %+v; the whole scan %+v", got, whole)
		}
	})
}

// singleBlockRanges is each of blocks top-level blocks as a range of its own.
func singleBlockRanges(blocks int) [][2]int {
	ranges := make([][2]int, blocks)
	for index := range ranges {
		ranges[index] = [2]int{index, index}
	}
	return ranges
}

// halfBlockRanges is blocks top-level blocks as two ranges, or as one where the document holds a
// single block.
func halfBlockRanges(blocks int) [][2]int {
	if blocks < 2 {
		return [][2]int{{0, blocks - 1}}
	}
	return [][2]int{{0, blocks/2 - 1}, {blocks / 2, blocks - 1}}
}

// firstOfEachQuestion is questions with the first declaration of each id kept, in order, as
// QuestionBlocks keeps them over a whole document.
func firstOfEachQuestion(questions []QuestionBlock) []QuestionBlock {
	first := make([]QuestionBlock, 0, len(questions))
	seen := map[string]bool{}
	for _, question := range questions {
		if seen[question.ID] {
			continue
		}
		seen[question.ID] = true
		first = append(first, question)
	}
	return first
}

// TestTheLayoutSaysWhetherItRecordsTheTasks holds Layout.TasksRecorded: a whole render's layout
// records every top-level block, so it answers the document's own task counts and true, and a
// layout holding fewer records than blocks answers none and false, which a caller writing a
// version's task counts tells from a document with no task. TasksRecorded is required by this test.
func TestTheLayoutSaysWhetherItRecordsTheTasks(t *testing.T) {
	t.Parallel()
	tasks := headPrimitive[func(layout *Layout) (TaskProgress, bool)](t, editCostProbe(t), "TasksRecorded")
	doc := parsedTree(t, "- [ ] one\n- [x] two\n\nText.\n")
	if want := CountTasks(doc); want.Total == 0 {
		t.Fatalf("the document holds %+v; the row needs task items", want)
	}
	if got, recorded := tasks(renderingOf(t, doc).layout); !recorded || got != CountTasks(doc) {
		t.Errorf("the layout records the tasks %+v (%v); the document holds %+v", got, recorded, CountTasks(doc))
	}
	for name, layout := range map[string]*Layout{"a nil layout": nil, "a layout recording no block of two": {ends: []uint32{1, 2}}} {
		if got, recorded := tasks(layout); recorded || got != (TaskProgress{}) {
			t.Errorf("%s answers %+v (%v); want no task and false", name, got, recorded)
		}
	}
}

// TestTheBlocksPointersEqualTheWholePointers holds BlockPointersOf, which the version's index
// reads the pointers of the blocks a write derived with: the pointers BlockPointers reads of a
// whole tree are, in document order, the ones BlockPointersOf answers for each typed block that
// is the first holder of its id - the rule the caller applies and the method does not. Over
// every shape of the corpus and over a document holding every `block[]` attribute the manifest
// declares, each with a canonical reference, a second one, a value no reference, and beside it a
// typed block repeating an id, one carrying none, a nested one and a value that is no list of
// strings. The test requires BlockPointersOf on its probe.
func TestTheBlocksPointersEqualTheWholePointers(t *testing.T) {
	t.Parallel()
	pointersOf := headPrimitive[func(id, blockType string, attrs Attrs) []BlockPointer](t, editCostProbe(t), "BlockPointersOf")
	check := func(t *testing.T, name string, tree *Node) int {
		t.Helper()
		var got []BlockPointer
		held := map[string]bool{}
		Walk(tree, func(node *Node) bool {
			if _, typed := active.Load().typedBlock(node.Type); !typed {
				return true
			}
			id := node.ID()
			if id = nulAsReplacement(id); id != "" {
				if held[id] {
					return true
				}
				held[id] = true
			}
			got = append(got, pointersOf(id, node.Type, node.Attrs)...)
			return true
		})
		want := BlockPointers(tree)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the blocks hold the pointers\n%+v\nthe whole tree's are\n%+v", name, got, want)
		}
		return len(want)
	}
	shapes, pointed := 0, 0
	for _, shape := range editCostCorpus(t) {
		pointed += check(t, shape.name, shape.tree)
		shapes++
	}
	t.Logf("shapes: %d, pointers over the corpus: %d", shapes, pointed)

	const (
		first  = "dispatch://CORE-1/spec#b-r1"
		second = "dispatch://CORE/artifact/handbook-md#b-d%C3%A9cision%3A1@v3"
	)
	manifest := active.Load()
	blocks, attributes := []*Node{paragraphOf(textOf("Intro."))}, 0
	for _, blockType := range active.Load().typedBlockNames() {
		names := manifest.pointerAttributes[blockType]
		if len(names) == 0 {
			continue
		}
		attrs := Attrs{BlockID: Some("b-" + blockType), Block: make(BlockValues)}
		for _, name := range names {
			// A block[] value is held as every reader decodes it, a list of strings
			// (decodeBlockValue), which is what the pointers are read from (appendBlockPointers).
			attrs.Block[name] = []string{first, "no reference at all", second}
			attributes++
		}
		blocks = append(blocks, &Node{Type: blockType, Attrs: attrs, Children: []*Node{paragraphOf(textOf("Body."))}})
	}
	if attributes == 0 {
		t.Fatal("the manifest declares no block[] attribute, so the rows hold no pointer")
	}
	t.Logf("block[] attributes the manifest declares: %d over %d typed blocks", attributes, len(blocks)-1)
	pointing := blocks[len(blocks)-1]
	repeated := cloneNode(pointing)
	nameless := cloneNode(pointing)
	nameless.SetID("")
	unlisted := cloneNode(pointing)
	unlisted.SetID("b-unlisted")
	unlisted.Attrs.Block[manifest.pointerAttributes[unlisted.Type][0]] = first
	nested := &Node{Type: "blockquote", Children: []*Node{cloneNode(pointing)}}
	nested.Children[0].SetID("b-nested")
	for name, tree := range map[string]*Node{
		"every block[] attribute the manifest declares": document(blocks...),
		"a typed block repeating the id of one before it": document(append(slices.Clone(blocks),
			repeated, paragraphOf(textOf("After.")))...),
		"a typed block carrying no id":       document(append(slices.Clone(blocks), nameless)...),
		"a value that is no list of strings": document(append(slices.Clone(blocks), unlisted)...),
		"a typed block inside a quote":       document(append(slices.Clone(blocks), nested)...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if found := check(t, name, tree); found == 0 {
				t.Error("the whole tree holds no pointer, so the row holds nothing to compare")
			}
		})
	}
}

// askServerAttributes reads the attributes the installed ask schema marks Server
// (BlockAttributeSchema.Server), which an approval carry asks the layout about.
// No attribute list is duplicated here: the layout records declared attributes independently
// of which names a caller requests.
func askServerAttributes(t testing.TB) []string {
	t.Helper()
	declared, ok := BlockTypeAttributes("ask")
	if !ok {
		t.Fatal("the installed schema declares no ask block")
	}
	var names []string
	for _, attr := range declared {
		if attr.Server {
			names = append(names, attr.Name)
		}
	}
	if len(names) == 0 {
		t.Fatal("the installed schema marks no attribute of an ask block as the server's")
	}
	return names
}

// wholeAskAttributeBlocks is the index of each top-level block of doc holding an ask block that
// carries one of names, read off the whole tree, which is what Layout.AskAttributeBlocks answers
// from the blocks.
func wholeAskAttributeBlocks(doc *Node, names []string) []int {
	var blocks []int
	for index, block := range doc.Children {
		held := false
		Walk(block, func(node *Node) bool {
			for _, name := range names {
				if _, carries := node.Attrs.Block[name]; carries && node.Type == "ask" {
					held = true
				}
			}
			return !held
		})
		if held {
			blocks = append(blocks, index)
		}
	}
	return blocks
}

// wholeMarkedCheckIDs is the block ids of the check blocks of block that carry a mark, read off
// the whole tree: `subject` or `program` held as a string, an empty one included, and neither
// held as null, as CheckMarksOf reads a check block.
func wholeMarkedCheckIDs(block *Node) []string {
	var ids []string
	Walk(block, func(node *Node) bool {
		if node.Type != "check" {
			return true
		}
		_, subject := node.Attrs.Block["subject"].(string)
		_, program := node.Attrs.Block["program"].(string)
		if subject || program {
			id := node.ID()
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

// TestTheBlocksApprovalFactsEqualTheWholeTree holds what an approval carry reads off the layout
// for the top-level blocks holding an ask block that carries one of
// the names the caller asks for, and the ids of the marked check blocks each block holds, are
// the ones a walk of the whole tree finds. Over every shape of the corpus, with the server's ask
// attributes, one attribute of the caller's own, a name no ask block declares and no name at
// all, and over rows holding an answered ask, an ask carrying an attribute no markdown writes, a
// check with each mark, one with both, one with neither, a check carrying no id, two marked
// checks in one block, and checks holding an empty program, null marks, and subject beside a
// null program: a mark is held where its attribute is a string, empty or not, and a null holds
// none. The test requires the layout approval methods on its probe.
func TestTheBlocksApprovalFactsEqualTheWholeTree(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	askBlocks := headPrimitive[func(layout *Layout, names []string) ([]int, bool)](t, probe, "AskAttributeBlocks")
	markedBlocks := headPrimitive[func(layout *Layout) []int](t, probe, "MarkedCheckBlocks")
	markedIDs := headPrimitive[func(layout *Layout, index int) []string](t, probe, "MarkedCheckIDs")
	server := askServerAttributes(t)
	check := func(t *testing.T, name string, doc *Node) (asks, marked int) {
		t.Helper()
		layout := renderingOf(t, doc).layout
		for _, names := range [][]string{server, {"urgency"}, {"no_such_attribute"}, nil} {
			got, ok := askBlocks(layout, names)
			want := wholeAskAttributeBlocks(doc, names)
			if !ok {
				t.Fatalf("%s: the layout cannot say which blocks hold %v", name, names)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: the blocks holding an ask block carrying %v are %v; the whole tree's are %v", name, names, got, want)
			}
		}
		var wantMarked []int
		for index, block := range doc.Children {
			ids := wholeMarkedCheckIDs(block)
			if len(ids) > 0 {
				wantMarked = append(wantMarked, index)
			}
			if got := markedIDs(layout, index); !slices.Equal(got, ids) {
				t.Errorf("%s: block %d holds the marked checks %v; the whole tree's are %v", name, index, got, ids)
			}
			marked += len(ids)
		}
		if got := markedBlocks(layout); !slices.Equal(got, wantMarked) {
			t.Errorf("%s: the blocks holding a marked check are %v; the whole tree's are %v", name, got, wantMarked)
		}
		return len(wholeAskAttributeBlocks(doc, server)), marked
	}
	shapes, asks, marked := 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		shapeAsks, shapeMarked := check(t, shape.name, shape.tree)
		asks, marked = asks+shapeAsks, marked+shapeMarked
		shapes++
	}
	t.Logf("shapes: %d, blocks holding an ask block with a server attribute: %d, marked checks: %d", shapes, asks, marked)

	answered := ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\" selected=\"[&#x22;REST&#x22;]\" answer=\"Ship REST first.\"}\nWhich transport?\n\n- REST: one\n- gRPC: two\n:::\n"
	open := ":::ask{#ask-2 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A: a\n- B: b\n:::\n"
	unwritten := parsedTree(t, "Intro.\n\n"+open)
	unwritten.Children[1].Attrs.Block["invalid"] = "the ask is void"
	twoChecks := parsedTree(t, ":::check{#b-c1 subject=\"production\"}\nOne.\n:::\n\n:::check{#b-c2 program=\"dispatch\"}\nTwo.\n:::\n")
	presence := parsedTree(t, ":::check{#b-c5 program=\"\"}\nFive.\n:::\n\n:::check{#b-c6 run=\"go test\"}\nSix.\n:::\n\n:::check{#b-c7 subject=\"code\"}\nSeven.\n:::\n")
	presence.Children[1].Attrs.Block["subject"] = nil
	presence.Children[1].Attrs.Block["program"] = nil
	presence.Children[2].Attrs.Block["program"] = nil
	for name, doc := range map[string]*Node{
		"an answered ask beside an open one":              parsedTree(t, answered+"\n"+open),
		"an ask carrying an attribute no markdown writes": unwritten,
		"a check with each mark, one with both and one with neither": parsedTree(t,
			":::check{#b-c1 subject=\"code\"}\nOne.\n:::\n\n:::check{#b-c2 program=\"dispatch\"}\nTwo.\n:::\n\n:::check{#b-c3 subject=\"graph\" program=\"legion\"}\nThree.\n:::\n\n:::check{#b-c4 run=\"go test\"}\nFour.\n:::\n"),
		"two marked checks in one block": document(paragraphOf(textOf("Intro.")),
			&Node{Type: "blockquote", Children: twoChecks.Children}),
		"a quoted ask and a marked check carrying no id": parsedTree(t,
			"> :::ask{#ask-3 urgency=\"med\" multiple=\"false\" state=\"resolved\"}\n> Which?\n>\n> - A: a\n> - B: b\n> :::\n\n:::check{subject=\"code\"}\nBody.\n:::\n"),
		"a check holding an empty program, one holding null marks, and one holding subject beside a null program": presence,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if asks, marked := check(t, name, doc); asks == 0 && marked == 0 {
				t.Error("the row holds no ask attribute and no marked check, so it compares nothing")
			}
		})
	}
}

// TestTheSplicedSumEqualsTheWholeRendersSum holds Layout.SpliceSum, which the approval carry
// compares its two sides with: for every shape of the corpus and
// every write of corpusWrites, the sum it answers is sha256.Sum256 of the markdown AgentSplice
// answers for the same change and of the whole render of the written document, and it declines
// exactly where AgentSplice declines, with its cause. SpliceSum is required on the probe.
func TestTheSplicedSumEqualsTheWholeRendersSum(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	spliceSum := headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string)](t, probe, "SpliceSum")
	agentSplice := headPrimitive[func(string, []BlockOffset, *Layout, []BlockRun, func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice")
	spliced, declined := 0, 0
	check := func(t *testing.T, name string, r editCostRendering, change blockChange) {
		t.Helper()
		read := func(index int) (*Node, error) { return change.next.Children[index], nil }
		markdown, _, _, ok, cause, _ := agentSplice(r.markdown, r.offsets, r.layout, change.runs, read)
		sum, gotOK, gotCause := spliceSum(r.markdown, r.offsets, r.layout, change.runs, read)
		if gotOK != ok || gotCause != cause {
			t.Errorf("%s: the sum answers %v (%q); the splice %v (%q)", name, gotOK, gotCause, ok, cause)
			return
		}
		if !ok {
			declined++
			if sum != ([32]byte{}) {
				t.Errorf("%s: the declined sum is %x; want none", name, sum)
			}
			return
		}
		spliced++
		if want := sha256.Sum256([]byte(markdown)); sum != want {
			t.Errorf("%s: the sum is %x; sha256 of the splice's markdown %x", name, sum, want)
		}
		whole, _, _, err := RenderWithLayout(change.next)
		if err != nil {
			t.Fatalf("%s: render the written document: %v", name, err)
		}
		if want := sha256.Sum256([]byte(whole)); sum != want {
			t.Errorf("%s: the sum is %x; sha256 of the whole render %x", name, sum, want)
		}
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		r := renderingOf(t, shape.tree)
		for _, change := range corpusWrites(t, shape.tree) {
			check(t, shape.name+": "+change.name, r, change)
		}
		// A change that keeps every block is the rendering itself, summed through no splice.
		kept := newBlockChanger(shape.tree, "kept", "every block kept").done()
		check(t, shape.name+": every block kept", r, kept)
		shapes++
	}
	t.Logf("shapes: %d, changes summed: %d, declined: %d", shapes, spliced, declined)
	if declined == 0 {
		t.Error("no change declined, so the sum's decline is never compared")
	}
}

// TestTheBareQuoteAnswersWhatTheQuoteAnswers holds LiveFinder.QuoteBare, which an edit asks
// where it tries another locator after a miss (docs' resolveEditQuote): over every shape of the
// corpus, over the quotes its textblocks hold, a quote no document holds, one that opens with a
// list item's marker and one written as a heading, each with every occurrence and with near, its
// range is Quote's wherever Quote finds one; a quote that matches nothing and an occurrence out
// of range are a miss errors.Is reads as ErrTargetNotFound, holding Quote's count of the matches
// and no nearest block; and an ambiguity is Quote's own answer. QuoteBare is required on the probe.
func TestTheBareQuoteAnswersWhatTheQuoteAnswers(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	findQuote := headPrimitive[func(*crdt.Doc, *crdt.YXmlFragment, string, *int, *int) (Range, error)](t, probe, "FindQuote")
	bare := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error)](t, probe, "FindQuoteBare")
	zero, one := 0, 1
	found, missed, ambiguous := 0, 0, 0
	check := func(t *testing.T, name string, doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, near *int) {
		t.Helper()
		for _, occurrence := range []*int{nil, &zero, &one} {
			for _, hint := range []*int{nil, near} {
				want, wantErr := findQuote(doc, fragment, quote, occurrence, hint)
				got, err := bare(doc, fragment, quote, occurrence, hint)
				var missing, wantMissing *ErrQuoteNotFound
				switch {
				case wantErr == nil:
					found++
					if got != want || err != nil {
						t.Errorf("%s: the bare quote %q (occurrence %v, near %v): %s; the quote answers %s", name, quote, deref(occurrence), deref(hint), quoteAnswer(got, err), quoteAnswer(want, wantErr))
					}
				case errors.As(wantErr, &wantMissing):
					missed++
					switch {
					case !errors.As(err, &missing) || !errors.Is(err, ErrTargetNotFound):
						t.Errorf("%s: the bare quote %q (occurrence %v) misses with %v; want a miss errors.Is reads as ErrTargetNotFound", name, quote, deref(occurrence), err)
					case len(missing.Nearest) > 0:
						t.Errorf("%s: the bare quote %q names the nearest blocks %v; want none", name, quote, missing.Nearest)
					case missing.Matches != wantMissing.Matches:
						t.Errorf("%s: the bare quote %q matched %d places; the quote %d", name, quote, missing.Matches, wantMissing.Matches)
					}
				default:
					ambiguous++
					if quoteAnswer(got, err) != quoteAnswer(want, wantErr) {
						t.Errorf("%s: the bare quote %q (occurrence %v, near %v): %s; the quote answers %s", name, quote, deref(occurrence), deref(hint), quoteAnswer(got, err), quoteAnswer(want, wantErr))
					}
				}
			}
		}
	}
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		doc, fragment := yjsDocument(t, shape.tree)
		tree, err := Read(fragment)
		if err != nil {
			t.Fatalf("%s: read: %v", shape.name, err)
		}
		quotes, positions := textblockQuotes(tree, 8)
		near := Size(tree) / 2
		for index, quote := range quotes {
			check(t, shape.name, doc, fragment, quote, &positions[min(index/3, len(positions)-1)])
		}
		for _, quote := range []string{"the", "no text of any document holds this quote", "- deploy", "## Title"} {
			check(t, shape.name, doc, fragment, quote, &near)
		}
		shapes++
	}
	t.Logf("shapes: %d, quotes found: %d, missed: %d, ambiguous: %d", shapes, found, missed, ambiguous)
	for name, count := range map[string]int{"found": found, "missed": missed, "ambiguous": ambiguous} {
		if count == 0 {
			t.Errorf("no quote was %s, so that answer is never compared", name)
		}
	}
}

// TestTheBlocksSinceEqualsDocumentSince holds the layout's since: the larger of the root node's
// since and the largest block since the layout keeps is DocumentSince of the whole tree, over the
// corpus before and after each single-block change, insert and delete, and on the future-block
// fixture of manifest_test.go, whose staged typed block raises the document's since to the
// schema's version.
//
//nolint:paralleltest // UseStagedBlockForTest installs a schema manifest the whole test process reads.
func TestTheBlocksSinceEqualsDocumentSince(t *testing.T) {
	if replayEquality(t) {
		return
	}
	equalityFreezeSerial(t)
	since := equalityPrimitive(t, editCostProbe(t), "LayoutSince", wholeLayoutSince)
	check := func(t *testing.T, name string, doc *Node, layout *Layout) {
		t.Helper()
		if got, want := since(doc, layout), DocumentSince(doc); got != want {
			t.Errorf("%s: the layout's since is %d; DocumentSince of the whole tree %d", name, got, want)
		}
	}
	mint := countingMint("since")
	shapes := 0
	for _, shape := range editCostCorpus(t) {
		r := renderingOf(t, shape.tree)
		check(t, shape.name, shape.tree, r.layout)
		for _, change := range editCostChanges(t, shape.tree, mint) {
			if next, ok := renderingAfter(t, r, change); ok {
				check(t, shape.name+": "+change.name, change.next, next.layout)
			}
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	restore, err := UseStagedBlockForTest("future", true)
	if err != nil {
		t.Fatalf("stage the future block as creatable: %v", err)
	}
	t.Cleanup(restore)
	future := parsedTree(t, "Question?\n\n:::future{#future-1}\nBody.\n:::\n")
	r := renderingOf(t, future)
	check(t, "a paragraph and a staged typed block", future, r.layout)
	if got, want := since(future, r.layout), SchemaVersion(); got != want {
		t.Errorf("the layout's since on the staged typed block is %d; the schema's version %d", got, want)
	}
}

// TestTheReadBackRendersNoWholeDocument checks the read-back's work: a write decided from touched
// blocks enters no whole check and renders no whole document. A fallback enters the whole check
// once and renders the documents newMisread reads back. A layout whose blocks do not each read as
// their own bytes alone, which the stored verdict names with the cause "unmeasured blocks" (a
// flagged block, or a first block opening front matter its own bytes leave open), decides nothing
// from its blocks, so a write beside it takes the fallback. The test requires both work
// observations.
func TestTheReadBackRendersNoWholeDocument(t *testing.T) {
	t.Parallel()
	const unmeasured = "unmeasured blocks"
	probe := editCostProbe(t)
	wholeWork := headPrimitive[func(run func()) (int, int)](t, probe, "WholeWork")
	verdict := headPrimitive[func(*Node, *Layout, *Node, []BlockRun) error](t, probe, "MisreadVerdict")
	readsBack := headPrimitive[func(*Node, *Layout, *Node, []BlockRun) bool](t, probe, "ReadsBack")
	stored := headPrimitive[func(layout *Layout, doc *Node) string](t, probe, "StoredVerdictCause")

	controls := document(paragraphOf(textOf("Intro.")), paragraphOf(textOf("After.")))
	if checks, renders := wholeWork(func() {
		if _, _, err := RenderWithBlockOffsets(controls); err != nil {
			t.Errorf("the whole offset render: %v", err)
		}
	}); checks != 0 || renders != 1 {
		t.Errorf("a whole offset render takes the whole read-back check %d times and renders %d whole documents; want 0 and 1", checks, renders)
	}
	if checks, renders := wholeWork(func() { ReadBackBlock(controls.Children[0]) }); checks != 0 || renders != 0 {
		t.Errorf("a block's read-back takes the whole read-back check %d times and renders %d whole documents; want neither", checks, renders)
	}

	shapes := 0
	var refused, wholeShapes []string
	for _, shape := range editCostCorpus(t) {
		if _, err := ReadBack(shape.tree); err != nil {
			continue
		}
		r := renderingOf(t, shape.tree)
		change := corpusWrites(t, shape.tree)[0]
		// The whole verdict, an oracle outside the code under test, runs outside the counted
		// region. A write it refuses does not read back: its touched block reads back otherwise,
		// so the block verdict takes the counted whole check and returns its refusal.
		if wholeErr := RefuseMisreadWrite(shape.tree, change.next); wholeErr != nil {
			var got error
			if checks, _ := wholeWork(func() { got = verdict(shape.tree, r.layout, change.next, change.runs) }); checks != 1 || !sameRefusal(got, wholeErr) {
				t.Errorf("%s: %s, which the whole verdict refuses (%v), takes the whole read-back check %d times and answers %v; want once, with that refusal", shape.name, change.name, wholeErr, checks, got)
			}
			refused = append(refused, shape.name)
			continue
		}
		cause := stored(r.layout, shape.tree)
		wantChecks, wantRenders := 0, 0
		if cause == unmeasured {
			wantChecks, wantRenders = 1, 2
			wholeShapes = append(wholeShapes, shape.name)
		}
		if checks, renders := wholeWork(func() {
			_ = verdict(shape.tree, r.layout, change.next, change.runs)
			readsBack(shape.tree, r.layout, change.next, change.runs)
		}); checks != wantChecks || renders != wantRenders {
			t.Errorf("%s: %s takes the whole read-back check %d times and renders %d whole documents; want %d and %d, the shape reading back and its layout's stored verdict naming the cause %q",
				shape.name, change.name, checks, renders, wantChecks, wantRenders, cause)
		}
		shapes++
	}
	t.Logf("shapes that read back: %d", shapes)
	t.Logf("shapes whose write the whole verdict refuses, each taking the whole check once: %d %v", len(refused), refused)
	t.Logf("shapes that read back with blocks of no measure (%q), each taking the whole check once: %d %v", unmeasured, len(wholeShapes), wholeShapes)

	for _, row := range misreadVerdictRows(t) {
		if row.checks < 0 {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := renderingOf(t, row.before)
			checks, renders := wholeWork(func() { _ = verdict(row.before, r.layout, row.change.next, row.change.runs) })
			if checks != row.checks || renders != row.renders {
				t.Errorf("the verdict takes the whole read-back check %d times and renders %d whole documents; want %d and %d", checks, renders, row.checks, row.renders)
			}
			switch cause := stored(r.layout, row.before); {
			case row.checks == 0 && cause == unmeasured:
				t.Errorf("the layout's stored verdict names the cause %q, beside which the blocks decide nothing; a write taking no whole check needs blocks that read as their own bytes alone", cause)
			case row.checks > 0 && row.verdict == "" && cause != unmeasured:
				t.Errorf("a write the whole verdict stores takes the whole check, and the layout's stored verdict names the cause %q; want %q", cause, unmeasured)
			}
		})
	}
}

// TestTheFragmentParseReadsFrontMatterOnlyAtTheStart checks a single block's parse: with
// front-matter recognition off `---\nx\n---` reads as a rule and a heading, as the whole parse
// reads it after a paragraph, and with it on as front matter; and every block of every corpus
// shape but the first, parsed with it off, reads as that block of the whole ParseRendering, apart
// from a block that calls a footnote label, which reads as a call only beside its definition: that
// block is read as the server reads it (the probe's ReadTouchedBlock), with front matter off and
// the layout's labels, and equals that block of the whole ParseRendering too wherever the
// layout's records say it reads at its place; wherever they do not, the server's read-back
// verdict or the agent edit's splice takes the whole path (serverWholePath).
func TestTheFragmentParseReadsFrontMatterOnlyAtTheStart(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	fragment := headPrimitive[func(markdown string, frontMatter bool) (*Node, error)](t, probe, "ParseRenderingFragment")
	read := headPrimitive[func(markdown string, layout *Layout, index int) ([]*Node, bool, error)](t, probe, "ReadTouchedBlock")
	stored := headPrimitive[func(layout *Layout, doc *Node) string](t, probe, "StoredVerdictCause")
	agentSplice := headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice")
	delimited := "---\nx\n---\n"
	off, err := fragment(delimited, false)
	if err != nil {
		t.Fatalf("the fragment parse of %q with front matter off: %v", delimited, err)
	}
	whole, err := ParseRendering("Intro.\n\n" + delimited)
	if err != nil {
		t.Fatalf("the whole parse of a paragraph and %q: %v", delimited, err)
	}
	if got, want := mintedAsOne(off, nil), mintedAsOne(document(whole.Children[1:]...), nil); got != want {
		t.Errorf("%q with front matter off reads as\n%s\nthe whole parse reads it after a paragraph as\n%s", delimited, got, want)
	}
	on, err := fragment(delimited, true)
	if err != nil {
		t.Fatalf("the fragment parse of %q with front matter on: %v", delimited, err)
	}
	if len(on.Children) != 1 || on.Children[0].Type != "frontmatter" {
		t.Errorf("%q with front matter on reads as\n%s\nwant one front-matter node", delimited, readerDump(on))
	}

	shapes, blocks, calls, wholeCalls := 0, 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		r := renderingOf(t, shape.tree)
		groups, err := renderingBlocks(r.markdown, r.layout)
		if err != nil {
			t.Fatalf("%s: the whole parse of its rendering: %v", shape.name, err)
		}
		for index := 1; index < len(r.layout.ends); index++ {
			if callsALabel(groups[index]) {
				// A call reads as a call only beside the definition it names, which the block's
				// bytes alone do not hold: the server reads the block with the layout's labels.
				calls++
				got, stands, err := read(r.markdown, r.layout, index)
				if !stands {
					if cause := serverWholePath(stored, agentSplice, r, shape.tree); cause == "" {
						t.Errorf("%s: the layout's records say block %d does not read at its place, and the server's verdicts decide the document from its blocks", shape.name, index)
					}
					wholeCalls++
					continue
				}
				if err != nil {
					t.Errorf("%s: block %d through the server's read: %v", shape.name, index, err)
					continue
				}
				if len(got) != len(groups[index]) {
					t.Errorf("%s: block %d through the server's read reads %d nodes; the whole parse reads %d", shape.name, index, len(got), len(groups[index]))
					continue
				}
				for node := range got {
					if !got[node].Equal(groups[index][node]) {
						t.Errorf("%s: node %d of block %d through the server's read reads as\n%s\nthe whole parse reads it as\n%s", shape.name, node, index, readerDump(got[node]), readerDump(groups[index][node]))
					}
				}
				continue
			}
			bytes := r.markdown[r.layout.start(index):r.layout.ends[index]]
			got, err := fragment(bytes, false)
			if err != nil {
				t.Errorf("%s: block %d (%q) with front matter off: %v", shape.name, index, bytes, err)
				continue
			}
			if got, want := mintedAsOne(got, nil), mintedAsOne(document(groups[index]...), nil); got != want {
				t.Errorf("%s: block %d (%q) with front matter off reads as\n%s\nthe whole parse reads it as\n%s", shape.name, index, bytes, got, want)
			}
			blocks++
		}
		shapes++
	}
	t.Logf("shapes: %d", shapes)
	t.Logf("blocks parsed apart from each document's first, by the fragment parse: %d", blocks)
	t.Logf("blocks calling a label their document defines, by the server's read: %d (of them where the layout's records say the block does not read at its place, which the server takes whole: %d)", calls, wholeCalls)
}

// callsALabel reports whether nodes, a block of the whole parse, hold a footnote call, which the
// parse resolved against a definition elsewhere in its document.
func callsALabel(nodes []*Node) bool {
	found := false
	for _, node := range nodes {
		Walk(node, func(n *Node) bool {
			found = found || n.Type == "footnote_reference"
			return !found
		})
	}
	return found
}

// The verbatim-writer inventory: every node type, mark type, attribute and text field of the
// schema, each rendered with each probe value in a document of the probe's block and a sentinel
// paragraph and parsed whole, with one row for each saying whether the layout flags the block
// that holds it or the renderer's own syntax holds the probe in.

// verbatimField is one writer the inventory covers: the node type or mark type that holds it, and
// the attribute's name or "" for the text the type itself writes.
type verbatimField struct{ owner, attribute string }

func (f verbatimField) String() string {
	if f.attribute == "" {
		return f.owner + "'s own text"
	}
	return f.owner + "." + f.attribute
}

// verbatimRow is the inventory's row for one field: flagged, with the rule the layout flags the
// block holding it by, or held, with the reason the renderer's own syntax holds a probe in. A
// flagged row's flags is the rule's own test of a value; nil flags the block whatever the value,
// as a front-matter node's text and an html node's value are flagged.
type verbatimRow struct {
	flagged bool
	flags   func(value string) bool
	reason  string
}

// holdsLineBreak and lineBreakOrFence are the two rules the flagged rows name.
func holdsLineBreak(value string) bool { return strings.Contains(value, "\n") }

func lineBreakOrFence(value string) bool {
	return holdsLineBreak(value) || strings.HasPrefix(value, "~") || strings.HasPrefix(value, "`")
}

// verbatimInventory is the inventory's rows, one for every field of the schema: a field with no
// row fails the inventory, which is how a writer added to the schema is found.
var verbatimInventory = buildVerbatimInventory()

func buildVerbatimInventory() map[verbatimField]verbatimRow {
	rows := map[verbatimField]verbatimRow{}
	fields := func(owner string, attributes ...string) []verbatimField {
		out := make([]verbatimField, 0, len(attributes))
		for _, attribute := range attributes {
			out = append(out, verbatimField{owner: owner, attribute: attribute})
		}
		return out
	}
	held := func(reason string, groups ...[]verbatimField) {
		for _, group := range groups {
			for _, field := range group {
				rows[field] = verbatimRow{reason: reason}
			}
		}
	}
	flagged := func(reason string, flags func(string) bool, groups ...[]verbatimField) {
		for _, group := range groups {
			for _, field := range group {
				rows[field] = verbatimRow{flagged: true, flags: flags, reason: reason}
			}
		}
	}

	flagged("a front-matter node's text and an html node's value are written as they stand, and only a first front-matter node the parser reads as closed front matter covering its whole rendering is exempt", nil,
		fields("frontmatter", ""), fields("html", "value"))
	flagged("an attribute the renderer writes as it stands, flagged where its value holds a line break or starts with a fence character", lineBreakOrFence,
		fields("code_block", "language"), fields("link", "title"), fields("image", "title"))
	flagged("a code span's text keeps its line feeds (writeInlineText), so a line break in it writes line-start syntax inside its paragraph", holdsLineBreak,
		fields("inlineCode", ""))

	held("the renderer escapes the text it writes",
		fields("text", ""), fields("image", "alt"))
	held("a text the renderer writes as a bare URL holds no line break; any other value is written as a link, whose destination is escaped",
		fields("text", verbatimBareURL))
	held("the renderer fences a code block with a run longer than any in its text (codeBlockFence)",
		fields("code_block", ""))
	held("the renderer escapes a link destination (escapeLinkDestination)",
		fields("image", "src"), fields("link", "href"))
	held("the renderer escapes a footnote label, writing a line break as a numeric character reference",
		fields("footnote_definition", "label"), fields("footnote_reference", "label"))
	held("the renderer writes it as the markdown's own syntax, never as the value's own characters",
		fields("heading", "level", "id"), fields("bullet_list", "spread"), fields("ordered_list", "order", "spread"),
		fields("list_item", "spread", "checked", "label", "listType"), fields("hardbreak", "isInline"),
		fields("table_cell", "alignment", "colspan", "colwidth", "rowspan"), fields("table_header", "alignment", "colspan", "colwidth", "rowspan"))
	held("the renderer writes no block id for a built-in node",
		fields("paragraph", BlockIDAttr), fields("heading", BlockIDAttr), fields("blockquote", BlockIDAttr),
		fields("bullet_list", BlockIDAttr), fields("ordered_list", BlockIDAttr), fields("list_item", BlockIDAttr),
		fields("code_block", BlockIDAttr), fields("hr", BlockIDAttr), fields("html", BlockIDAttr),
		fields("table", BlockIDAttr), fields("table_header_row", BlockIDAttr), fields("table_row", BlockIDAttr),
		fields("table_cell", BlockIDAttr), fields("table_header", BlockIDAttr),
		fields("footnote_definition", BlockIDAttr), fields("frontmatter", BlockIDAttr))
	held("the directive writer escapes a typed block's id and attribute values (escapeDirectiveAttribute), and the schema refuses a value of another kind",
		fields("callout", BlockIDAttr, "kind", "title"),
		fields("ask", BlockIDAttr, "answer", "answered_at", "answered_by", "copied_from", "copied_from_document", "invalid", "multiple", "selected", "shaped", "state", "urgency"),
		fields("requirement", BlockIDAttr, "about", "base", "kind", "removes", "supports", "under"),
		fields("plan_task", BlockIDAttr, "attests", "docs", "issue", "merges", "needs", "owner", "parent", "pull_request", "serves", "size", "skills", "steps", "workspace"),
		fields("check", BlockIDAttr, "base", "branches", "ci_check", "ci_repo", "job", "negative_control", "procedure", "program", "removes", "run", "runner", "selector", "serves", "statement", "subject", "surface", "time_limit", "when"),
		fields("decision", BlockIDAttr, "decided_by", "from_ask", "kept_by", "kept_text_sum", "replaced", "shaped", "uncertainty", "uncertainty_reason"),
		fields("reading", BlockIDAttr),
		fields("plan_role", BlockIDAttr, "model", "type"),
		fields("component", BlockIDAttr, "base", "joins", "kind", "name", "removes", "under"),
		fields("conclusion", BlockIDAttr, "difference", "no_statement", "statement"))
	held("the rendering writes no anchor mark at all (renderedMarks)",
		fields("proofSuggestion", "", "id", "by"), fields("proofComment", "", "id", "by"), fields("proofFlagged", "", "id", "by"),
		fields("proofApproved", "", "id", "by"), fields("proofAuthored", "", "id", "by"), fields("dispatchAsk", "", "id", "by"))
	held("the type writes no text of its own: the text its text nodes hold is the text field",
		fields("doc", ""), fields("paragraph", ""), fields("heading", ""), fields("blockquote", ""),
		fields("bullet_list", ""), fields("ordered_list", ""), fields("list_item", ""), fields("hr", ""),
		fields("hardbreak", ""), fields("image", ""), fields("html", ""), fields("table", ""),
		fields("table_header_row", ""), fields("table_row", ""), fields("table_cell", ""), fields("table_header", ""),
		fields("footnote_definition", ""), fields("footnote_reference", ""),
		fields("strong", ""), fields("emphasis", ""), fields("strike_through", ""), fields("link", ""),
		fields("callout", ""), fields("ask", ""), fields("requirement", ""), fields("plan_task", ""),
		fields("check", ""), fields("decision", ""), fields("reading", ""), fields("plan_role", ""),
		fields("component", ""), fields("conclusion", ""))
	return rows
}

// verbatimBareURL is the field of the text path that writes a URL as it stands
// (isBareURLLink), a branch of the text field rather than an attribute of the schema.
const verbatimBareURL = "the bare-URL path"

// verbatimURL is the URL-shaped probe value, and verbatimSentinel the paragraph written after the
// probe's block: a field leaks where that paragraph does not come back as one paragraph holding
// its own text.
const (
	verbatimURL       = "https://example.com/probe"
	verbatimSentinel  = "The sentinel paragraph."
	verbatimLineStart = "\n~~~\n[x]: u\n- a"
)

// verbatimProbes is the values the inventory writes into field: a line break followed by
// line-start block syntax, a value starting with each fence character, the two verbatim-text
// values that a fence the renderer chooses meets (a backtick before a line break and a
// tilde run, and a tilde before a backtick), and, for a text field, a URL-shaped value, which
// the bare-URL path takes only where the whole value is one.
func verbatimProbes(field verbatimField) []string {
	probes := []string{verbatimLineStart, "~note", "`note", "`\n~~~", "~`"}
	switch field.attribute {
	case verbatimBareURL:
		values := []string{verbatimURL}
		for _, probe := range probes {
			values = append(values, verbatimURL+probe)
		}
		return values
	case "":
		return append(probes, verbatimURL)
	}
	return probes
}

// verbatimNodeAttributes is each built-in node type's attributes, which the manifest does not
// declare (it declares the typed blocks' own), and verbatimMarkAttributes each mark type's. A
// type the manifest declares that neither names fails the inventory, so a type added to the
// schema is covered before it ships.
var verbatimNodeAttributes = map[string][]string{
	"doc":                 nil,
	"paragraph":           {BlockIDAttr},
	"heading":             {"level", "id", BlockIDAttr},
	"blockquote":          {BlockIDAttr},
	"bullet_list":         {"spread", BlockIDAttr},
	"ordered_list":        {"order", "spread", BlockIDAttr},
	"list_item":           {"spread", "checked", "label", "listType", BlockIDAttr},
	"code_block":          {"language", BlockIDAttr},
	"hr":                  {BlockIDAttr},
	"hardbreak":           {"isInline"},
	"image":               {"src", "alt", "title"},
	"html":                {"value", BlockIDAttr},
	"table":               {BlockIDAttr},
	"table_header_row":    {BlockIDAttr},
	"table_row":           {BlockIDAttr},
	"table_cell":          {"alignment", "colspan", "colwidth", "rowspan", BlockIDAttr},
	"table_header":        {"alignment", "colspan", "colwidth", "rowspan", BlockIDAttr},
	"footnote_definition": {"label", BlockIDAttr},
	"footnote_reference":  {"label"},
	"frontmatter":         {BlockIDAttr},
	"text":                {verbatimBareURL},
}

var verbatimMarkAttributes = map[string][]string{
	"strong":          nil,
	"emphasis":        nil,
	"inlineCode":      nil,
	"strike_through":  nil,
	"link":            {"href", "title"},
	"proofSuggestion": {"id", "by"},
	"proofComment":    {"id", "by"},
	"proofFlagged":    {"id", "by"},
	"proofApproved":   {"id", "by"},
	"proofAuthored":   {"id", "by"},
	"dispatchAsk":     {"id", "by"},
}

// verbatimFields is every field of the schema the inventory covers, in a fixed order: for each
// node type and mark type the manifest declares, the text it writes of its own and each of its
// attributes, the manifest's own for a typed block.
func verbatimFields(t testing.TB) []verbatimField {
	t.Helper()
	var manifest struct {
		Nodes []struct{ Name string } `json:"nodes"`
		Marks []struct{ Name string } `json:"marks"`
		Types []struct {
			Name       string         `json:"name"`
			Attributes map[string]any `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(SchemaJSON(), &manifest); err != nil {
		t.Fatalf("read the schema manifest: %v", err)
	}
	var fields []verbatimField
	owner := func(name string, attributes []string) {
		fields = append(fields, verbatimField{owner: name})
		for _, attribute := range attributes {
			fields = append(fields, verbatimField{owner: name, attribute: attribute})
		}
	}
	for _, node := range manifest.Nodes {
		attributes, named := verbatimNodeAttributes[node.Name]
		if !named {
			t.Errorf("the manifest declares the node type %q, which verbatimNodeAttributes does not name: name its attributes, and give each a row", node.Name)
			continue
		}
		owner(node.Name, attributes)
	}
	for _, mark := range manifest.Marks {
		attributes, named := verbatimMarkAttributes[mark.Name]
		if !named {
			t.Errorf("the manifest declares the mark type %q, which verbatimMarkAttributes does not name: name its attributes, and give each a row", mark.Name)
			continue
		}
		owner(mark.Name, attributes)
	}
	for _, typed := range manifest.Types {
		attributes := []string{BlockIDAttr}
		for name := range typed.Attributes {
			attributes = append(attributes, name)
		}
		slices.Sort(attributes)
		owner(typed.Name, attributes)
	}
	if len(fields) == 0 {
		t.Fatal("the schema manifest declares no node type")
	}
	return fields
}

// verbatimHolder is a node of owner holding ordinary values, and the top-level block that holds
// it; ok is false for a type no block holds a node of.
func verbatimHolder(owner string) (node, block *Node, ok bool) {
	switch owner {
	case "doc":
		return nil, nil, false
	case "paragraph":
		node = paragraphOf(textOf("probe"))
		return node, node, true
	case "heading":
		node = headingOf(2, "probe")
		return node, node, true
	case "blockquote":
		node = &Node{Type: "blockquote", Children: []*Node{paragraph("probe")}}
		return node, node, true
	case "bullet_list":
		node = bulletList(false, listItem(false, paragraph("probe")))
		return node, node, true
	case "ordered_list":
		node = &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("probe"))}}
		return node, node, true
	case "list_item":
		node = listItem(false, paragraph("probe"))
		return node, bulletList(false, node), true
	case "code_block":
		node = codeBlockOf(nil, "probe")
		return node, node, true
	case "hr":
		node = &Node{Type: "hr"}
		return node, node, true
	case "hardbreak":
		node = &Node{Type: "hardbreak"}
		return node, paragraphOf(textOf("before"), node, textOf("after")), true
	case "image":
		node = &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("alt"), Title: Null[string]()}}}
		return node, paragraphOf(textOf("before "), node, textOf(" after")), true
	case "html":
		node = &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<span>html</span>")}}}
		return node, paragraphOf(textOf("before "), node, textOf(" after")), true
	case "text":
		node = textOf("probe")
		return node, paragraphOf(textOf("before "), node, textOf(" after")), true
	case "footnote_definition":
		node = footnoteDefinition("fn", paragraph("probe"))
		return node, node, true
	case "footnote_reference":
		node = &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("fn")}}}
		return node, paragraphOf(textOf("See "), node), true
	case "frontmatter":
		node = frontmatterOf("---\nx\n---")
		return node, node, true
	case "table", "table_header_row", "table_row", "table_header", "table_cell":
		table := spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}, {1, 1}})
		switch owner {
		case "table":
			return table, table, true
		case "table_header_row":
			return table.Children[0], table, true
		case "table_row":
			return table.Children[1], table, true
		case "table_header":
			return table.Children[0].Children[0], table, true
		}
		return table.Children[1].Children[0], table, true
	}
	if typ, typed := active.Load().typedBlock(owner); typed {
		attrs := Attrs{BlockID: Some("probe-block"), Block: BlockValues(active.Load().defaultAttributes(typ))}
		node = &Node{Type: owner, Attrs: attrs, Children: []*Node{paragraph("probe")}}
		return node, node, true
	}
	if active.Load().marks[owner] {
		node = textOf("probe", Mark{Type: owner, Attrs: decodeMarkAttrs(owner, map[string]any{"id": "m1", "by": "user:edit-cost", "href": "https://example.com", "title": nil}, false)})
		return node, paragraphOf(textOf("before "), node, textOf(" after")), true
	}
	return nil, nil, false
}

// verbatimBlock is the top-level block of a node of field's owner carrying value in that field;
// ok is false where the type holds no such field (a node that writes no text of its own) or no
// block holds it.
func verbatimBlock(field verbatimField, value string) (block *Node, ok bool) {
	node, block, ok := verbatimHolder(field.owner)
	if !ok {
		return nil, false
	}
	switch {
	case field.attribute == verbatimBareURL:
		node.Text = value
		node.Marks = []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(value), Title: Null[string]()}}}}
	case field.attribute != "" && len(node.Marks) > 0:
		mark := &node.Marks[0]
		raw := mark.Attrs.asMap(mark.Type, false)
		raw[field.attribute] = value
		mark.Attrs = decodeMarkAttrs(mark.Type, raw, false)
	case field.attribute != "":
		raw := node.Attrs.asMap(node.Type, false)
		if raw == nil {
			raw = make(map[string]any)
		}
		raw[field.attribute] = value
		node.Attrs = active.Load().decodeNodeAttrs(node.Type, raw, false, false)
	case node.Type == "text":
		node.Text = value
	case node.Type == "code_block" || node.Type == "frontmatter":
		node.Children = []*Node{textOf(value)}
	default:
		// The type writes no text of its own: its text nodes' is the text field.
		return nil, false
	}
	return block, true
}

// verbatimLeak is how value, written into field, changes how the document reads past the field's
// own construct, or "": the probe's block and a sentinel paragraph are rendered and parsed whole,
// and the field leaks where the sentinel does not come back as one paragraph holding its own text
// or the probe's block does not come back as the parse of its rendering alone. A value the schema
// or the renderer refuses reaches no markdown, and so leaks nothing.
func verbatimLeak(field verbatimField, value string) string {
	block, ok := verbatimBlock(field, value)
	if !ok {
		return ""
	}
	markdown, err := Render(document(cloneNode(block), paragraphOf(textOf(verbatimSentinel))))
	if err != nil {
		return ""
	}
	alone, err := Render(document(cloneNode(block)))
	if err != nil {
		return ""
	}
	whole, err := ParseRendering(markdown)
	if err != nil {
		return fmt.Sprintf("the document's rendering (%q) does not read back: %v", markdown, err)
	}
	apart, err := ParseRendering(alone)
	if err != nil {
		return fmt.Sprintf("the block's own rendering (%q) does not read back: %v", alone, err)
	}
	if len(whole.Children) == 0 {
		return fmt.Sprintf("the document's rendering (%q) reads back as no block at all", markdown)
	}
	last := whole.Children[len(whole.Children)-1]
	if last.Type != "paragraph" || TextContent(last) != verbatimSentinel {
		return fmt.Sprintf("the sentinel paragraph comes back from %q as a %s holding %q", markdown, last.Type, TextContent(last))
	}
	if got, want := mintedAsOne(document(whole.Children[:len(whole.Children)-1]...), nil), mintedAsOne(apart, nil); got != want {
		return fmt.Sprintf("the probe's block comes back from %q as\n%s\nand from its own rendering as\n%s", markdown, got, want)
	}
	return ""
}

// TestEveryVerbatimWriterIsFlagged checks the verbatim-writer inventory: every node type,
// mark type, attribute and text field of the schema has one row, flagged with the rule the layout
// flags its block by or held with the reason the renderer's own syntax holds a probe in; it fails
// on a field with no row, on a field that leaks with no flagged row, on a held row whose
// probe leaks, and on a held row whose probe makes the flag mark a block it does not mark
// holding no probe, and each flagged row's rule is held to the flag the layout writes. Under the
// narrowed rule each flagged row's leaking probe makes an agent edit of
// the paragraph after its block decline with the cause `verbatim text`, and where the writer has a
// probe that reads back (verbatimReadBackProbes) that probe's edit splices. The flag is a
// required probe method.
func TestEveryVerbatimWriterIsFlagged(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	cause := headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause")
	agentSplice := headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice")
	// decision is the agent edit's splice of the sentinel paragraph after block.
	decision := func(block *Node) (bool, string) {
		doc := document(cloneNode(block), paragraphOf(textOf(verbatimSentinel)))
		r := renderingOf(t, doc)
		change := editedAt(t, doc, 1)
		_, _, _, ok, why, _ := agentSplice(r.markdown, r.offsets, r.layout, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
		return ok, why
	}
	fields := verbatimFields(t)
	leaking := 0
	for _, field := range fields {
		row, named := verbatimInventory[field]
		if !named {
			t.Errorf("%s has no row in the inventory: flag it with the layout's rule, or hold it with the reason the renderer's own syntax holds a probe in", field)
			continue
		}
		if row.flagged {
			for _, block := range verbatimReadBackBlocks(field) {
				if spliced, why := decision(block); !spliced {
					t.Errorf("%s holding a probe that reads back at its place: the agent edit beside it declined (%q); want it spliced, of the block\n%s", field, why, narrowedRendering(document(block)))
				}
			}
		}
		leaked := false
		for _, value := range verbatimProbes(field) {
			block, ok := verbatimBlock(field, value)
			// The rule the row names, which flags the block holding this value or does not.
			flags := row.flagged && (row.flags == nil || row.flags(value))
			if leak := verbatimLeak(field, value); leak != "" {
				leaked = true
				if !flags {
					t.Errorf("%s holding %q leaks past its own construct, and the row does not flag it (%s): %s", field, value, row.reason, leak)
				}
			}
			if !flags {
				if !row.flagged && ok {
					_, plain, holds := verbatimHolder(field.owner)
					if got := cause(block, false); got != "" && (!holds || cause(plain, false) == "") {
						t.Errorf("%s holding %q is held (%s), and the block holding it is flagged %q, which the block holding no probe is not", field, value, row.reason, got)
					}
				}
				continue
			}
			if !ok {
				t.Errorf("%s is flagged (%s), and no block of the schema holds it", field, row.reason)
				continue
			}
			if cause(block, false) == "" {
				t.Errorf("%s holding %q is not flagged; its row's rule is %s", field, value, row.reason)
			}
			if verbatimLeak(field, value) == "" {
				continue
			}
			if spliced, why := decision(block); spliced || why != wantVerbatimCause {
				t.Errorf("%s holding %q leaks past its own construct, and the agent edit beside it answered spliced %v (%q); want a decline with the cause %q", field, value, spliced, why, wantVerbatimCause)
			}
		}
		if leaked {
			leaking++
		}
		if _, plain, ok := verbatimHolder(field.owner); row.flagged && row.flags != nil && ok {
			if got := cause(plain, false); got != "" {
				t.Errorf("a block holding %s with no probe in it is flagged %q; its row's rule is %s", field, got, row.reason)
			}
		}
	}
	t.Logf("fields: %d, of which %d leak past their own construct", len(fields), leaking)
	closed := frontmatterOf("---\nx\n---")
	if got := cause(closed, true); got != "" {
		t.Errorf("a front-matter node the parser reads as closed front matter is flagged %q as the document's first block; want it exempt there", got)
	}
	if cause(closed, false) == "" {
		t.Error("a front-matter node the parser reads as closed front matter is not flagged after the first block; want it flagged there")
	}
}

// verbatimReadBackBlocks is, for each flagged writer that has one, a block holding each probe
// value that reads back at its place, which the narrowed rule clears: a
// mid-line inline html tag, a code span across lines, a link's and an image's one-line title
// starting with a fence character and a link title across lines, and a code block language
// starting with a tilde; and the first front-matter node's closed front matter, which the writer
// rule exempts. The later front-matter node has none. Each block holds the value as an editor
// writes it, in a paragraph's line of text: the inventory's holder (verbatimHolder) carries
// attributes on its marks no rendering writes, which reads back otherwise whatever the value.
func verbatimReadBackBlocks(field verbatimField) []*Node {
	image := func(title string) *Node {
		return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/i.png"), Alt: Some("alt"), Title: Some(title)}}}
	}
	switch field {
	case verbatimField{owner: "html", attribute: "value"}:
		return []*Node{narrowedParagraph(narrowedHTML("<span>")), narrowedParagraph(narrowedHTML("</span>")),
			narrowedParagraph(narrowedHTML("<br/>")), narrowedParagraph(narrowedHTML("<!-- c -->"))}
	case verbatimField{owner: "inlineCode"}:
		return []*Node{narrowedParagraph(textOf("a\nb", Mark{Type: "inlineCode"}))}
	case verbatimField{owner: "link", attribute: "title"}:
		return []*Node{narrowedParagraph(narrowedLink("~note")), narrowedParagraph(narrowedLink("a\nb"))}
	case verbatimField{owner: "image", attribute: "title"}:
		return []*Node{narrowedParagraph(image("~note"))}
	case verbatimField{owner: "code_block", attribute: "language"}:
		return []*Node{codeBlockOf("~x", "x := 1")}
	case verbatimField{owner: "frontmatter"}:
		return []*Node{frontmatterOf("---\nx\n---")}
	}
	return nil
}

// TestTheSparseDocumentPrimitivesAnswerForTheWholeDocument checks that a stand-in occupies its
// block's positions and can be filled in place; operation runs reconstruct the resulting
// document; and the census, stamp and repeated-id check equal their whole-document counterparts.
// These tests require the sparse-document methods rather than a whole-document stand-in.
func TestTheSparseDocumentPrimitivesAnswerForTheWholeDocument(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	sparseDocument := headPrimitive[func(bounds []Range) (any, error)](t, probe, "SparseDocument")
	fill := headPrimitive[func(sparse any, index int, block *Node) error](t, probe, "SparseFill")
	liveIndex := headPrimitive[func(sparse any, index int) (int, bool, bool)](t, probe, "SparseLiveIndex")
	splicing := headPrimitive[func(sparse any, index, deleted int, blocks []*Node) any](t, probe, "SparseSplicing")
	sparseRuns := headPrimitive[func(sparse any, liveBlocks int) ([]BlockRun, []*Node)](t, probe, "SparseRuns")
	census := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment) (map[string]int, []int, error)](t, probe, "BlockIDCensus")
	stamp := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment, sparse any) (int, error)](t, probe, "SparseStamp")
	repeated := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment, live, next any, named *Node) error](t, probe, "SparseRepeatedBlockID")
	readBlock := headPrimitive[func(*crdt.Doc, *crdt.YXmlFragment, int) (*Node, bool, error)](t, probe, "ReadBlockInTransaction")
	bounds := headPrimitive[func(*crdt.Doc, *crdt.YXmlFragment, []Range) ([]Range, error)](t, probe, "BlockBounds")

	// stampedBlocks is the top-level index of each block EnsureBlockIDsCount writes an id into,
	// taken from the stamp itself: the ids a block carries before and after it differ.
	stampedBlocks := func(tree *Node) []int {
		ids := func(block *Node) string {
			var held []string
			Walk(block, func(node *Node) bool {
				if node.Type != "doc" && !isInlineNodeType(node.Type) {
					if id := node.ID(); id != "" && !strings.ContainsRune(id, 0) {
						held = append(held, id)
					}
				}
				return true
			})
			return fmt.Sprint(held)
		}
		stamped := cloneNode(tree)
		EnsureBlockIDsCount(stamped)
		var blocks []int
		for index, block := range tree.Children {
			if ids(block) != ids(stamped.Children[index]) {
				blocks = append(blocks, index)
			}
		}
		return blocks
	}
	for _, shape := range editCostCorpus(t) {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			whole := identified(cloneNode(shape.tree))
			doc, fragment := yjsDocument(t, whole)
			at, err := bounds(doc, fragment, nil)
			if err != nil {
				t.Fatalf("the blocks' bounds: %v", err)
			}
			if len(at) != len(whole.Children) {
				t.Fatalf("the document holds %d blocks and %d bounds", len(whole.Children), len(at))
			}
			// The sparse document: a stand-in at each block's own bounds, with the block an
			// operation touches filled from its read.
			sparse, err := sparseDocument(at)
			if err != nil {
				t.Fatalf("the sparse document of bounds %v: %v", at, err)
			}
			for index := range at {
				if live, ok, unfilled := liveIndex(sparse, index); !ok || live != index || !unfilled {
					t.Fatalf("the stand-in for block %d answers %d, %v, unfilled %v", index, live, ok, unfilled)
				}
			}
			touched := len(at) / 2
			block, _, err := readBlock(doc, fragment, touched)
			if err != nil {
				t.Fatalf("read block %d: %v", touched, err)
			}
			if err := fill(sparse, touched, block); err != nil {
				t.Fatalf("fill block %d: %v", touched, err)
			}
			if _, _, unfilled := liveIndex(sparse, touched); unfilled {
				t.Error("a filled stand-in answers unfilled")
			}

			// The operation: the touched block deleted, which is a block of the live document the
			// change no longer holds.
			next := splicing(sparse, touched, 1, nil)
			runs, brought := sparseRuns(next, len(at))
			if len(brought) != 0 {
				t.Errorf("a delete brings %d blocks; it brings none", len(brought))
			}
			// The runs make the operation's own document of the live one: the kept blocks as they
			// stand, the changed and inserted ones from the blocks the change brought, and the
			// deleted ones left out, as every reader of a change applies them.
			built, err := appliedRuns(cloneNode(whole), runs, brought)
			if err != nil {
				t.Fatalf("the runs %v of a delete do not cover the live document: %v", runs, err)
			}
			want := document(append(append([]*Node{}, whole.Children[:touched]...), whole.Children[touched+1:]...)...)
			if !built.Equal(want) {
				t.Errorf("the runs of a delete make %q; the whole document holds %q", renderedOrNil(built), renderedOrNil(want))
			}

			counts, repair, err := census(doc, fragment)
			if err != nil {
				t.Fatalf("the block id census: %v", err)
			}
			if got, want := fmt.Sprint(counts), fmt.Sprint(blockIDCounts(whole)); got != want {
				t.Errorf("the census counts %s; the whole tree counts %s", got, want)
			}
			if got, want := fmt.Sprint(repair), fmt.Sprint(stampedBlocks(whole)); got != want {
				t.Errorf("the census names %s for the stamp; the whole stamp writes into %s", got, want)
			}

			stamped := cloneNode(whole)
			if got, err := stamp(doc, fragment, sparse); err != nil || got != EnsureBlockIDsCount(stamped) {
				t.Errorf("the sparse stamp writes %d ids (%v); the whole stamp writes %d", got, err, EnsureBlockIDsCount(stamped))
			}
			// A write naming the id of a block the edit did not read is refused, as it is over the
			// whole document.
			for _, index := range []int{0, len(whole.Children) - 1} {
				id := whole.Children[index].ID()
				if id == "" {
					continue
				}
				named := document(&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: []*Node{textOf("Written.")}})
				inserted := splicing(next, len(at)-1, 0, []*Node{cloneNode(named.Children[0])})
				wholeInserted := document(append(append([]*Node{}, want.Children...), cloneNode(named.Children[0]))...)
				got := repeated(doc, fragment, next, inserted, named)
				if diff := errorDiff(RepeatedBlockID(want, wholeInserted, named), got); diff != "" {
					t.Errorf("a write naming block %d's id: %s", index, diff)
				}
			}
		})
	}
}

// appliedRuns is tree with the change runs and blocks describe applied to its top-level blocks: a
// kept run's blocks as they stand, a changed and an inserted run's taken from blocks, a deleted
// run's left out, as wholeSubstitutedDocument applies a change to a document read whole.
func appliedRuns(tree *Node, runs []BlockRun, blocks []*Node) (*Node, error) {
	next := &Node{Type: tree.Type, Attrs: tree.Attrs}
	old, taken := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept, BlockChanged, BlockDeleted:
			if old+run.Blocks > len(tree.Children) {
				return nil, fmt.Errorf("a run of %d blocks at block %d of %d", run.Blocks, old, len(tree.Children))
			}
		}
		switch run.Edit {
		case BlockKept:
			next.Children = append(next.Children, tree.Children[old:old+run.Blocks]...)
			old += run.Blocks
		case BlockChanged, BlockInserted:
			if taken+run.Blocks > len(blocks) {
				return nil, fmt.Errorf("a run of %d new blocks at block %d of %d", run.Blocks, taken, len(blocks))
			}
			next.Children = append(next.Children, blocks[taken:taken+run.Blocks]...)
			taken += run.Blocks
			if run.Edit == BlockChanged {
				old += run.Blocks
			}
		case BlockDeleted:
			old += run.Blocks
		default:
			return nil, fmt.Errorf("a run of no edit at block %d", old)
		}
	}
	if old != len(tree.Children) || taken != len(blocks) {
		return nil, fmt.Errorf("the runs take %d of %d blocks and %d of %d new ones", old, len(tree.Children), taken, len(blocks))
	}
	return next, nil
}
