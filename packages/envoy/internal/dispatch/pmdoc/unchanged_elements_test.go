package pmdoc

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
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

// tearStored gives the stored paragraph at path a second text behind its first, which is not how the
// writer stores it.
func tearStored(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, path []int) {
	t.Helper()
	doc.Transact(func(txn *crdt.Transaction) {
		for _, index := range path {
			fragment = &fragment.Children()[index].(*crdt.YXmlElement).YXmlFragment
		}
		second := crdt.NewYXmlText()
		second.Insert(nil, 0, "second", crdt.Attributes{"strong": map[string]any{}})
		fragment.InsertText(txn, 1, second)
	})
}

type storedDocument struct {
	name    string
	doc     *crdt.Doc
	inexact int
}

func oddDocuments(t *testing.T) []storedDocument {
	t.Helper()
	textElement := storedParagraph("odd", "a")
	textElement.InsertElement(nil, 1, crdt.NewYXmlElement("text"))
	var documents []storedDocument
	for _, odd := range []struct {
		name    string
		element *crdt.YXmlElement
		inexact int
	}{
		{"an emptied text", storedParagraph("odd", ""), 0},
		{"an empty text behind words", storedParagraph("odd", "a", ""), 0},
		{"an empty text in front of words", storedParagraph("odd", "", "a"), 0},
		{"two texts side by side", storedParagraph("odd", "a", "b"), 1},
		{"two texts with an empty one between", storedParagraph("odd", "a", "", "b"), 1},
		{"an element of the type text", textElement, 1},
	} {
		doc := crdt.New(crdt.WithClientID(1))
		fragment := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			fragment.InsertElement(txn, 0, storedParagraph("first", "First."))
			fragment.InsertElement(txn, 1, odd.element)
			fragment.InsertElement(txn, 2, storedParagraph("last", "Last."))
		})
		documents = append(documents, storedDocument{odd.name, doc, odd.inexact})
	}
	ask, err := Parse(":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n\nAfter.\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, ask, crdt.WithClientID(1))
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.Children()[0].(*crdt.YXmlElement).DeleteAttribute(txn, "multiple")
	})
	return append(documents, storedDocument{"an ask without an attribute that has a written default", doc, 1})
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

func TestAReadAfterAChangeTakesEachUntouchedBlockFromTheReadBefore(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name    string
		touched int
		make    func(txn *crdt.Transaction, fragment *crdt.YXmlFragment)
	}{
		{"nothing", -1, func(*crdt.Transaction, *crdt.YXmlFragment) {}},
		{"a second text in the first block", 0, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
			second := crdt.NewYXmlText()
			second.Insert(nil, 0, "second", nil)
			fragment.Children()[0].(*crdt.YXmlElement).InsertText(txn, 1, second)
		}},
		{"words in the last block", 1, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
			children := fragment.Children()
			children[len(children)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText).Insert(txn, 0, "New words. ", nil)
		}},
		{"a block put in front", -1, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) {
			fragment.InsertElement(txn, 0, storedParagraph("new", "New."))
		}},
		{"the first block deleted", -1, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) { fragment.Delete(txn, 0, 1) }},
	} {
		read := 0
		for _, document := range oddDocuments(t) {
			name := change.name + ", beside " + document.name
			fragment := document.doc.GetXmlFragment("prosemirror")
			before, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatalf("%s: read the document: %v", name, err)
			}
			kept := map[*crdt.YXmlElement]*Node{}
			children := fragment.Children()
			for index, child := range children {
				if touched := change.touched; index != touched && (touched != 1 || index != len(children)-1) {
					kept[child.(*crdt.YXmlElement)] = before.Node().Children[index]
				}
			}
			document.doc.Transact(func(txn *crdt.Transaction) { change.make(txn, fragment) })
			after, err := ReadUnsharedAfter(before, fragment, func(block *crdt.YXmlElement) *Node { return kept[block] })
			want, wantErr := ReadUnshared(fragment)
			if fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Fatalf("%s: the read answers the error %v, and one of the whole document %v", name, err, wantErr)
			}
			if err != nil {
				continue
			}
			read++
			if !after.Node().EqualWithBlockIDs(want.Node()) {
				t.Errorf("%s: the read differs from one of the whole document", name)
			}
			assertInexactNodesAreTheUnequalOnes(t, name, fragment, after.Node(), after.inexact.nodes)
			for index, child := range fragment.Children() {
				if block := kept[child.(*crdt.YXmlElement)]; block != nil && after.Node().Children[index] != block {
					t.Errorf("%s: block %d was read again", name, index)
				}
			}
		}
		if read == 0 {
			t.Errorf("no document holds %s", change.name)
		}
	}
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
	for _, document := range oddDocuments(t) {
		if inexact, read := inexactNodesOf(t, document.name, document.doc); !read || inexact != document.inexact {
			t.Errorf("%s: read %t with %d inexact nodes, want %d", document.name, read, inexact, document.inexact)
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
	if unchanged := unchangedElements(fragment, before, runs, tree); len(unchanged) != 0 {
		t.Errorf("%d nodes of a document that was not read from the fragment are taken as unchanged", len(unchanged))
	}
}

type TwinDocuments struct {
	t               *testing.T
	whole, skipping *crdt.Doc
}

func NewTwinDocuments(t *testing.T, stored *crdt.Doc) TwinDocuments {
	t.Helper()
	update := crdt.EncodeStateAsUpdateV1(stored, nil)
	twin := func() *crdt.Doc {
		doc := crdt.New(crdt.WithClientID(2))
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("copy the stored document: %v", err)
		}
		return doc
	}
	return TwinDocuments{t: t, whole: twin(), skipping: twin()}
}

func (d TwinDocuments) Write(name string, edit func(stored *Node) *Node) (want *Node, unchanged map[*Node]*crdt.YXmlElement) {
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
	unchanged = unchangedElements(fragment, before, runs, want)
	for node, element := range unchanged {
		if !equalYElementPNode(element, node, nil) {
			d.t.Errorf("%s: the write skips %s %q, which differs from its stored element", name, node.Type, node.ID())
		}
	}
	wholeErr := d.whole.TransactE(func(txn *crdt.Transaction) error {
		return UpdateDocument(txn, wholeFragment, valid, before.Node())
	})
	var written ValidDocument
	since := d.skipping.StateVector()[d.skipping.ClientID()]
	skippingErr := d.skipping.TransactE(func(txn *crdt.Transaction) (err error) {
		written, err = UpdateEditedDocument(txn, fragment, before, runs, valid, before.Node())
		d.compareAuthored(name+", before the commit", fragment, since)
		return err
	})
	d.compareAuthored(name, fragment, since)
	if fmt.Sprint(wholeErr) != fmt.Sprint(skippingErr) {
		d.t.Errorf("%s: the write that skips ends with %v, the whole compare with %v", name, skippingErr, wholeErr)
	}
	if !bytes.Equal(crdt.EncodeStateAsUpdateV1(d.whole, nil), crdt.EncodeStateAsUpdateV1(d.skipping, nil)) {
		d.t.Errorf("%s: the write that skips stores another update than the whole compare", name)
	}
	if skippingErr == nil {
		d.compareRead(name, fragment, written)
	}
	return want, unchanged
}

func (d TwinDocuments) compareAuthored(name string, fragment *crdt.YXmlFragment, since uint64) {
	d.t.Helper()
	whole, err := AuthoredTextRuns(fragment, d.skipping.ClientID(), since, nil)
	if err != nil {
		d.t.Fatalf("%s: read the text that the write left: %v", name, err)
	}
	if got, err := AuthoredTextSince(fragment, d.skipping.ClientID(), since); err != nil || !reflect.DeepEqual(got, whole) {
		d.t.Errorf("%s: the written blocks hold the new text %v (%v), the whole document %v", name, got, err, whole)
	}
}

func (d TwinDocuments) compareRead(name string, fragment *crdt.YXmlFragment, written ValidDocument) {
	d.t.Helper()
	whole, err := ReadUnshared(fragment)
	if err != nil || written.Node() == nil {
		if err == nil || written.Node() != nil {
			d.t.Errorf("%s: the whole read ends with %v, and the write answers a document: %t", name, err, written.Node() != nil)
		}
		return
	}
	if !written.Node().EqualWithBlockIDs(whole.Node()) {
		d.t.Errorf("%s: the write answers another document than a whole read", name)
	}
	var compareInexact func(got, want *Node)
	compareInexact = func(got, want *Node) {
		if written.inexact.nodes[got] != whole.inexact.nodes[want] {
			d.t.Errorf("%s: the write calls %s %q inexact: %t, a whole read: %t",
				name, got.Type, got.ID(), written.inexact.nodes[got], whole.inexact.nodes[want])
		}
		for index, child := range want.Children {
			compareInexact(got.Children[index], child)
		}
	}
	if !d.t.Failed() {
		compareInexact(written.Node(), whole.Node())
	}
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
		torn     [][]int
		edit     func(doc *Node)
		skips    [][]int
	}{
		{"a block changed between two others", "First.\n\nSecond.\n\nThird.\n", nil, nil, nil, change(1), [][]int{{0}, {2}}},
		{"a list whose item had no id before the edit", "- a\n- b\n\nSecond.\n\nThird.\n", []int{0, 1}, nil, nil, change(1), [][]int{{2}}},
		{"a block beside an emptied one", "First.\n\nSecond.\n\nThird.\n", nil, [][]int{{0}}, nil, change(1), [][]int{{0}, {2}}},
		{"a block beside one of two texts", "First.\n\nSecond.\n\nThird.\n", nil, nil, [][]int{{0}}, change(1), [][]int{{2}}},
		{"blocks between one of two texts and the change", "First.\n\nSecond.\n\nThird.\n\nFourth.\n", nil, nil, [][]int{{0}}, change(3), [][]int{{1}, {2}}},
		{"a table with a changed cell", table, nil, nil, nil, change(1, 2, 1, 0), [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 4}, {2}}},
		{"a table with emptied cells and a changed one", table, nil, [][]int{{1, 1, 0, 0}, {1, 3, 1, 0}}, nil, change(1, 4, 1, 0), [][]int{{0}, {1, 0}, {1, 1}, {1, 2}, {1, 3}, {2}}},
		{"a table with cells of two texts and a changed one", table, nil, nil, [][]int{{1, 1, 0, 0}, {1, 3, 1, 0}}, change(1, 4, 1, 0), [][]int{{0}, {1, 0}, {1, 2}, {2}}},
		{"a table with a cell of two texts in the changed row", table, nil, nil, [][]int{{1, 2, 0, 0}}, change(1, 2, 1, 0), [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 4}, {2}}},
		{"a table that lost a row", table, nil, nil, [][]int{{1, 1, 0, 0}}, func(doc *Node) {
			doc.Children[1].Children = slices.Delete(doc.Children[1].Children, 2, 3)
		}, [][]int{{0}, {1, 0}, {1, 2}, {1, 3}, {2}}},
		{"a table that gained a row", table, nil, nil, [][]int{{1, 3, 0, 0}}, func(doc *Node) {
			row := cloneNode(doc.Children[1].Children[2])
			Walk(row, func(node *Node) bool {
				node.Attrs.BlockID = Attr[string]{}
				return true
			})
			doc.Children[1].Children = slices.Insert(doc.Children[1].Children, 2, row)
			EnsureBlockIDs(doc)
		}, [][]int{{0}, {1, 0}, {1, 1}, {1, 3}, {1, 5}, {2}}},
		{"a table whose header changed", table, nil, nil, nil, change(1, 0, 0, 0), [][]int{{0}, {2}}},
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
			for _, path := range test.torn {
				tearStored(t, doc, fragment, path)
			}
			want, unchanged := NewTwinDocuments(t, doc).Write(test.name, func(stored *Node) *Node {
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
			twins := NewTwinDocuments(t, stored)
			for range 2 {
				var kinds []string
				edits++
				want, unchanged := twins.Write(fmt.Sprintf("%s, trial %d", source.name, trial), func(stored *Node) *Node {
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
	documents := oddDocuments(t)
	for _, test := range textScriptCases() {
		doc := runTextScript(test.script)
		fragment := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			fragment.Children()[0].(*crdt.YXmlElement).SetAttributeValue(txn, BlockIDAttr, "script")
		})
		if _, err := ReadUnshared(fragment); err == nil {
			documents = append(documents, storedDocument{name: test.name, doc: doc})
		}
	}
	for _, document := range documents {
		twins := NewTwinDocuments(t, document.doc)
		for _, position := range []string{"first", "last"} {
			added := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Added " + position + "."}}}
			want, _ := twins.Write(document.name+", a block added "+position, func(stored *Node) *Node {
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
