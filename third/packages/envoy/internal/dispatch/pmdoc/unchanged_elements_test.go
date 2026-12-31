package pmdoc

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func storedParagraph(id string, texts ...string) *crdt.YXmlElement {
	paragraph := crdt.NewYXmlElement("paragraph")
	paragraph.SetAttributeValue(nil, BlockIDAttr, id)
	for index, words := range texts {
		text := crdt.NewYXmlText()
		text.Insert(nil, 0, words, nil)
		paragraph.InsertText(nil, index, text)
	}
	return paragraph
}

type storedDocument struct {
	name string
	doc  *crdt.Doc
}

func inexactDocuments(t *testing.T) []storedDocument {
	t.Helper()
	textElement := storedParagraph("odd", "a")
	textElement.InsertElement(nil, 1, crdt.NewYXmlElement("text"))
	var documents []storedDocument
	for _, odd := range []struct {
		name    string
		element *crdt.YXmlElement
	}{
		{"an emptied text", storedParagraph("odd", "")},
		{"two texts side by side", storedParagraph("odd", "a", "b")},
		{"an element of the type text", textElement},
	} {
		doc := crdt.New(crdt.WithClientID(1))
		fragment := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			fragment.InsertElement(txn, 0, storedParagraph("first", "First."))
			fragment.InsertElement(txn, 1, odd.element)
			fragment.InsertElement(txn, 2, storedParagraph("last", "Last."))
		})
		documents = append(documents, storedDocument{odd.name, doc})
	}
	ask, err := Parse(":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, ask, crdt.WithClientID(1))
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.Children()[0].(*crdt.YXmlElement).DeleteAttribute(txn, "multiple")
	})
	return append(documents, storedDocument{"an ask without an attribute that has a written default", doc})
}

func assertInexactNodesAreTheUnequalOnes(t *testing.T, name string, fragment *crdt.YXmlFragment, node *Node, inexact map[*Node]bool) {
	t.Helper()
	var elements []*crdt.YXmlElement
	for _, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName != "text" {
			elements = append(elements, element)
		}
	}
	nodes := slices.DeleteFunc(slices.Clone(node.Children), func(child *Node) bool { return child.Type == "text" })
	if len(elements) != len(nodes) {
		t.Fatalf("%s: %s %q holds %d elements and was read with %d nodes", name, node.Type, node.ID(), len(elements), len(nodes))
	}
	for index, element := range elements {
		if equal := equalYElementPNode(element, nodes[index], nil); equal == inexact[nodes[index]] {
			t.Errorf("%s: %s %q equals its element: %t, and the read calls it inexact: %t",
				name, nodes[index].Type, nodes[index].ID(), equal, inexact[nodes[index]])
		}
		assertInexactNodesAreTheUnequalOnes(t, name, &element.YXmlFragment, nodes[index], inexact)
	}
}

func inexactNodesOf(t *testing.T, name string, doc *crdt.Doc) (inexact int, read bool) {
	t.Helper()
	fragment := doc.GetXmlFragment("prosemirror")
	valid, err := ReadUnshared(fragment)
	if err != nil {
		return 0, false
	}
	assertInexactNodesAreTheUnequalOnes(t, name, fragment, valid.Node(), valid.inexact.nodes)
	return len(valid.inexact.nodes), true
}

func TestAReadCallsInexactEachNodeThatDiffersFromItsElement(t *testing.T) {
	t.Parallel()
	written, exact := 0, 0
	for _, corpus := range corpusMarkdown(t) {
		tree, err := Parse(corpus.markdown)
		if err != nil {
			continue
		}
		inexact, read := inexactNodesOf(t, corpus.name, updatedDoc(t, tree))
		if !read {
			t.Errorf("%s: the document that Update wrote is refused", corpus.name)
		}
		written++
		if inexact == 0 {
			exact++
		}
	}
	if 10*exact < 9*written {
		t.Errorf("%d of the %d corpus documents were read exactly, want at least nine in ten", exact, written)
	}
	for _, fixture := range loadFixtures(t) {
		browser := crdt.New()
		if err := crdt.ApplyUpdateV1(browser, fixture.YjsUpdateV1, nil); err != nil {
			t.Fatalf("%s: %v", fixture.Name, err)
		}
		inexactNodesOf(t, fixture.Name, browser)
	}
	for _, test := range textScriptCases() {
		inexactNodesOf(t, test.name, runTextScript(test.script))
	}
	for _, test := range itemsCases() {
		inexactNodesOf(t, test.name, itemsDoc(test.items()...))
	}
	for _, document := range inexactDocuments(t) {
		if inexact, read := inexactNodesOf(t, document.name, document.doc); !read || inexact != 1 {
			t.Errorf("%s: read %t with %d inexact nodes, want one", document.name, read, inexact)
		}
	}
}

func elementsIn(fragment *crdt.YXmlFragment) []*crdt.YXmlElement {
	var elements []*crdt.YXmlElement
	for _, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			elements = append(append(elements, element), elementsIn(&element.YXmlFragment)...)
		}
	}
	return elements
}

func TestAReadOfAnOddAttributeCallsInexactEachNodeThatDiffersFromItsElement(t *testing.T) {
	t.Parallel()
	tree, err := Parse("# Heading\n\n3. one\n4. two\n\n- [x] done\n\n" +
		"| a | b |\n| --- | :-: |\n| ![alt](https://example.com/a.png \"title\") | <b>c</b> |\n\n" +
		"```go\ncode\n```\n\nwords  \nafter[^n]\n\n[^n]: Note.\n\n:::callout{kind=\"note\" title=\"Odd\"}\nBody.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	values := []any{nil, 7, 1.5, math.NaN(), "odd", true, []any{"x", 2.5, nil}, []any{}, map[string]any{"a": nil}, map[string]any{}}
	_, plain := writeTree(t, tree, crdt.WithClientID(1))
	documents, readable := 0, 0
	for index, element := range elementsIn(plain) {
		for name := range element.GetAttributeValues() {
			for _, value := range values {
				doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
				doc.Transact(func(txn *crdt.Transaction) {
					elementsIn(fragment)[index].SetAttributeValue(txn, name, value)
				})
				documents++
				if _, read := inexactNodesOf(t, fmt.Sprintf("%s with %s %#v", element.NodeName, name, value), doc); read {
					readable++
				}
			}
		}
	}
	if 2*readable < documents {
		t.Errorf("%d of %d documents with an odd attribute were read, want at least half", readable, documents)
	}
}

func TestOnlyADocumentReadFromItsElementsSaysWhichNodesAreInexact(t *testing.T) {
	t.Parallel()
	tree, err := Parse("First.\n\nLast.\n")
	if err != nil {
		t.Fatal(err)
	}
	_, fragment := writeTree(t, tree, crdt.WithClientID(1))
	before, err := ValidateReadDocument(tree)
	if err != nil {
		t.Fatal(err)
	}
	runs := (&RenderedDocument{Tree: tree}).RunsTo(tree)
	if unchanged := unchangedElements(fragment, before.Sparse().Document(), runs, tree); len(unchanged) != 0 {
		t.Errorf("%d nodes of a document that was not read from the fragment are taken as unchanged", len(unchanged))
	}
}

type twinDocuments struct {
	t               *testing.T
	whole, skipping *crdt.Doc
}

func newTwinDocuments(t *testing.T, stored *crdt.Doc) twinDocuments {
	t.Helper()
	update := crdt.EncodeStateAsUpdateV1(stored, nil)
	twin := func() *crdt.Doc {
		doc := crdt.New(crdt.WithClientID(2))
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("copy the stored document: %v", err)
		}
		return doc
	}
	return twinDocuments{t: t, whole: twin(), skipping: twin()}
}

func (d twinDocuments) write(name string, edit func(stored *Node) *Node) (want *Node, unchanged map[*Node]*crdt.YXmlElement) {
	d.t.Helper()
	wholeFragment, fragment := d.whole.GetXmlFragment("prosemirror"), d.skipping.GetXmlFragment("prosemirror")
	before, err := ReadUnshared(fragment)
	if err != nil {
		d.t.Fatalf("%s: read the stored document: %v", name, err)
	}
	valid, err := ValidateDocument(edit(before.Node()), "a test's edit")
	if err != nil {
		return nil, nil
	}
	want = valid.Node()
	runs := (&RenderedDocument{Tree: before.Node()}).RunsTo(want)
	unchanged = unchangedElements(fragment, before.Sparse().Document(), runs, want)
	for node, element := range unchanged {
		if !equalYElementPNode(element, node, nil) {
			d.t.Errorf("%s: the write skips %s %q, which differs from its stored element", name, node.Type, node.ID())
		}
	}
	wholeErr := d.whole.TransactE(func(txn *crdt.Transaction) error {
		return UpdateDocument(txn, wholeFragment, valid, before.Node())
	})
	skippingErr := d.skipping.TransactE(func(txn *crdt.Transaction) error {
		return UpdateEditedDocument(txn, fragment, before.Sparse().Document(), runs, valid, before.Node())
	})
	if fmt.Sprint(wholeErr) != fmt.Sprint(skippingErr) {
		d.t.Errorf("%s: the write that skips ends with %v, the whole compare with %v", name, skippingErr, wholeErr)
	}
	if !bytes.Equal(crdt.EncodeStateAsUpdateV1(d.whole, nil), crdt.EncodeStateAsUpdateV1(d.skipping, nil)) {
		d.t.Errorf("%s: the write that skips stores another update than the whole compare", name)
	}
	return want, unchanged
}

func TestAWriteSkipsWhatTheEditLeftAlone(t *testing.T) {
	t.Parallel()
	const table = "Intro.\n\n| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n| a3 | b3 |\n| a4 | b4 |\n\nAfter.\n"
	at := func(doc *Node, path []int) *Node {
		node := doc
		for _, index := range path {
			node = node.Children[index]
		}
		return node
	}
	change := func(path ...int) func(*Node) {
		return func(doc *Node) { at(doc, path).Children = []*Node{{Type: "text", Text: "changed"}} }
	}
	for _, test := range []struct {
		name     string
		markdown string
		unnamed  []int
		emptied  [][]int
		edit     func(doc *Node)
		skips    [][]int
	}{
		{"a block changed between two others", "First.\n\nSecond.\n\nThird.\n", nil, nil, change(1), [][]int{{0}, {2}}},
		{"a list whose item had no id before the edit", "- a\n- b\n\nSecond.\n\nThird.\n", []int{0, 1}, nil, change(1), [][]int{{2}}},
		{"a block beside an emptied one", "First.\n\nSecond.\n\nThird.\n", nil, [][]int{{0}}, change(1), [][]int{{2}}},
		{"blocks between an emptied one and the change", "First.\n\nSecond.\n\nThird.\n\nFourth.\n", nil, [][]int{{0}}, change(3), [][]int{{1}, {2}}},
		{"a table with a changed cell", table, nil, nil, change(1, 2, 1, 0), [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 4}, {2}}},
		{"a table with emptied cells and a changed one", table, nil, [][]int{{1, 1, 0, 0}, {1, 3, 1, 0}}, change(1, 4, 1, 0), [][]int{{0}, {1, 0}, {1, 2}, {2}}},
		{"a table with an emptied cell in the changed row", table, nil, [][]int{{1, 2, 0, 0}}, change(1, 2, 1, 0), [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 4}, {2}}},
		{"a table that lost a row", table, nil, [][]int{{1, 1, 0, 0}}, func(doc *Node) {
			doc.Children[1].Children = slices.Delete(doc.Children[1].Children, 2, 3)
		}, [][]int{{0}, {1, 0}, {1, 2}, {1, 3}, {2}}},
		{"a table that gained a row", table, nil, [][]int{{1, 3, 0, 0}}, func(doc *Node) {
			row := cloneNode(doc.Children[1].Children[2])
			Walk(row, func(node *Node) bool {
				node.Attrs.BlockID = Attr[string]{}
				return true
			})
			doc.Children[1].Children = slices.Insert(doc.Children[1].Children, 2, row)
			EnsureBlockIDs(doc)
		}, [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 5}, {2}}},
		{"a table whose header changed", table, nil, nil, change(1, 0, 0, 0), [][]int{{0}, {2}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := ParseWithBlockIDs(test.markdown, counterBlockIDs())
			if err != nil {
				t.Fatal(err)
			}
			if test.unnamed != nil {
				at(tree, test.unnamed).Attrs.BlockID = Attr[string]{}
			}
			doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
			if test.emptied != nil {
				for _, path := range test.emptied {
					at(tree, path).Children = nil
				}
				writeUpdate(t, doc, fragment, tree)
			}
			want, unchanged := newTwinDocuments(t, doc).write(test.name, func(stored *Node) *Node {
				edited := cloneNode(stored)
				EnsureBlockIDs(edited)
				test.edit(edited)
				return edited
			})
			if want == nil {
				t.Fatal("the edited document is refused")
			}
			skips := make(map[*Node]bool)
			for _, path := range test.skips {
				node := at(want, path)
				skips[node] = true
				if unchanged[node] == nil {
					t.Errorf("the write compares %s %v, which the edit left alone", node.Type, path)
				}
			}
			for node := range unchanged {
				if !skips[node] {
					t.Errorf("the write skips %s %q, want it compared", node.Type, node.ID())
				}
			}
		})
	}
}

func TestAWriteThatSkipsUnchangedBlocksStoresTheSameUpdate(t *testing.T) {
	t.Parallel()
	type source struct {
		name   string
		doc    *Node
		trials int
		large  bool
	}
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7, 1))}
	sources := []source{
		{"a small generated document", generatedDocument(t, 1), 40, false},
		{"a large generated document", generatedDocument(t, 20_000), 40, true},
	}
	for _, corpus := range corpusMarkdown(t) {
		if doc, err := Parse(corpus.markdown); err == nil && len(doc.Children) > 0 {
			sources = append(sources, source{corpus.name, doc, 1, false})
		}
	}
	edits, written, turn := 0, 0, 0
	for _, source := range sources {
		for trial := range source.trials {
			before := cloneNode(source.doc)
			ensureBlockIDs(before, editor.mint)
			switch turn++; turn % 4 {
			case 2:
				editor.dropNestedID(before)
			case 3:
				editor.breakIDs(before)
			}
			stored, _ := writeTree(t, before, crdt.WithClientID(1))
			twins := newTwinDocuments(t, stored)
			for range 2 {
				var kinds []string
				edits++
				want, unchanged := twins.write(fmt.Sprintf("%s, trial %d", source.name, trial), func(stored *Node) *Node {
					named := cloneNode(stored)
					ensureBlockIDs(named, editor.mint)
					var after *Node
					after, kinds = editor.edit(named, 1+editor.random.IntN(3))
					return after
				})
				if want == nil {
					continue
				}
				written++
				if source.large && len(unchanged) == 0 {
					t.Errorf("%s, trial %d, %v: the write skips no block", source.name, trial, kinds)
				}
				if t.Failed() {
					t.Fatalf("%s, trial %d: the edits were %v", source.name, trial, kinds)
				}
			}
		}
	}
	if 4*written < edits {
		t.Errorf("%d of %d edits were written, want at least a quarter", written, edits)
	}
}

func (e *blockEditor) dropNestedID(doc *Node) {
	nested := collect(doc, func(node *Node) bool { return node.ID() != "" && !slices.Contains(doc.Children, node) })
	if len(nested) == 0 {
		return
	}
	node := nested[e.random.IntN(len(nested))]
	id := node.Attrs.BlockID
	node.Attrs.BlockID = Attr[string]{}
	if doc.Validate() != nil {
		node.Attrs.BlockID = id
	}
}

func TestAWriteIntoAnInexactDocumentStoresTheSameUpdate(t *testing.T) {
	t.Parallel()
	documents := inexactDocuments(t)
	for _, test := range textScriptCases() {
		doc := runTextScript(test.script)
		fragment := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			fragment.Children()[0].(*crdt.YXmlElement).SetAttributeValue(txn, BlockIDAttr, "script")
		})
		if _, err := ReadUnshared(fragment); err == nil {
			documents = append(documents, storedDocument{test.name, doc})
		}
	}
	for _, document := range documents {
		twins := newTwinDocuments(t, document.doc)
		for _, position := range []string{"first", "last"} {
			added := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Added " + position + "."}}}
			want, _ := twins.write(document.name+", a block added "+position, func(stored *Node) *Node {
				edited := cloneNode(stored)
				if position == "first" {
					edited.Children = slices.Insert(edited.Children, 0, added)
				} else {
					edited.Children = append(edited.Children, added)
				}
				EnsureBlockIDs(edited)
				return edited
			})
			if want == nil {
				t.Errorf("%s: the document with a block added %s is refused", document.name, position)
			}
		}
	}
}

func tableOf(t *testing.T, rows, columns int) *Node {
	t.Helper()
	var markdown strings.Builder
	markdown.WriteString("Intro.\n\n" + strings.Repeat("| head ", columns) + "|\n" + strings.Repeat("| --- ", columns) + "|\n")
	for row := range rows {
		for column := range columns {
			fmt.Fprintf(&markdown, "| r%dc%d **bold** `code` ", row, column)
		}
		markdown.WriteString("|\n")
	}
	markdown.WriteString("\nAfter.\n")
	tree, err := Parse(markdown.String())
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func emptyStored(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, tree, node *Node) {
	t.Helper()
	node.Children = nil
	writeUpdate(t, doc, fragment, tree)
	if valid, err := ReadUnshared(fragment); err != nil || len(valid.inexact.nodes) == 0 {
		t.Fatalf("the emptied %s left no inexact node (%v)", node.Type, err)
	}
}

func childrenListedBy(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, edit func(doc *Node)) uint64 {
	t.Helper()
	before, err := ReadUnshared(fragment)
	if err != nil {
		t.Fatal(err)
	}
	edited := cloneNode(before.Node())
	edit(edited)
	want, err := ValidateDocument(edited, "a test's edit")
	if err != nil {
		t.Fatal(err)
	}
	runs := (&RenderedDocument{Tree: before.Node()}).RunsTo(edited)
	from := UpdateWork()
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return UpdateEditedDocument(txn, fragment, before.Sparse().Document(), runs, want, before.Node())
	}); err != nil {
		t.Fatal(err)
	}
	listed := UpdateWork() - from
	requireUpdateReadBack(t, fragment, edited)
	return listed
}

//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestAnEditOfOneCellListsTheOtherRowsAndNotTheirCells(t *testing.T) {
	const short, long, listsOfTheTable = 186, 787, 6
	for _, emptied := range []bool{false, true} {
		for _, columns := range []int{2, 8} {
			listed := func(rows int) uint64 {
				tree := tableOf(t, rows, columns)
				doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
				if emptied {
					emptyStored(t, doc, fragment, tree, tree.Children[1].Children[1].Children[0].Children[0])
				}
				return childrenListedBy(t, doc, fragment, func(doc *Node) {
					row := doc.Children[1].Children[rows]
					row.Children[columns-1].Children[0].Children = []*Node{{Type: "text", Text: "changed"}}
				})
			}
			if grown := listed(long) - listed(short); grown > listsOfTheTable*(long-short) {
				t.Errorf("%d columns, a cell emptied %t: %d more rows made the write list %d more children, want at most %d a row",
					columns, emptied, long-short, grown, listsOfTheTable)
			}
		}
	}
}

//nolint:paralleltest // it counts the children that the writes of the whole process list (UpdateWork).
func TestAnEditOfOneBlockListsNothingInTheOthers(t *testing.T) {
	for _, emptied := range []bool{false, true} {
		listed := func(items int) uint64 {
			tree, err := Parse("Intro.\n\n" + strings.Repeat("- an item\n", items) + "\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree, crdt.WithClientID(1))
			if emptied {
				emptyStored(t, doc, fragment, tree, tree.Children[0])
			}
			return childrenListedBy(t, doc, fragment, func(doc *Node) {
				doc.Children[2].Children = []*Node{{Type: "text", Text: "changed"}}
			})
		}
		if short, long := listed(5), listed(500); long != short {
			t.Errorf("a block emptied %t: beside a list of 500 items the write lists %d children, beside one of 5 items %d", emptied, long, short)
		}
	}
}
