package pmdoc

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestUpdateFromEmptyEqualsAuthoredByBrowser(t *testing.T) {
	t.Parallel()
	for _, fx := range loadFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}

			doc := crdt.New(crdt.WithClientID(1))
			frag := doc.GetXmlFragment("prosemirror")
			doc.Transact(func(txn *crdt.Transaction) {
				err = Update(txn, frag, want)
			})
			if err != nil {
				t.Fatal(err)
			}

			got, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				t.Fatal("Read after Update differs from want")
			}

			pm := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil))
			if live := asTheLiveDocumentHoldsIt(want); !pm.Equal(live) {
				actual, _ := pm.JSON()
				expected, _ := live.JSON()
				t.Fatalf("y-prosemirror decodes Go-authored bytes differently\n got: %s\nwant: %s", actual, expected)
			}
		})
	}
}

// TestABlockWriteKeepingAStagedAttributeReadsNoBlockItKeeps holds a block write
// (UpdateDocumentBlocks) of a task that keeps the staged attribute it holds - its workspace, which
// this build reads and cannot create - to reading none of the blocks it keeps: beside a kept block
// of a type this build does not read, which a read of the whole document refuses, the write is
// taken. A task given the workspace a kept task holds is taken too, that kept task read for it,
// and one given a workspace no block holds is refused.
//
//nolint:paralleltest // it makes this process create the staged elements while it writes each seed.
func TestABlockWriteKeepingAStagedAttributeReadsNoBlockItKeeps(t *testing.T) {
	task := func(id, workspace, body string) string {
		if workspace != "" {
			workspace = ` workspace="` + workspace + `"`
		}
		return ":::plan_task{#" + id + ` steps="implementer"` + workspace + "}\n" + body + "\n:::\n"
	}
	for _, row := range []struct {
		name, seed, wanted string
		unreadKept, refuse bool
	}{
		{"a task keeping its workspace beside a block this build does not read", task("build", "worktree", "Build the parser."), task("build", "worktree", "Build the parser, edited."), true, false},
		{"a task given the workspace a kept task holds", task("build", "", "Build the parser.") + "\n" + task("review", "worktree", "Review it."), task("build", "worktree", "Build the parser."), false, false},
		{"a task given a workspace no block holds", task("build", "", "Build the parser.") + "\nAfter.\n", task("build", "worktree", "Build the parser."), false, true},
	} {
		seed, err := Parse(row.seed)
		if err != nil {
			t.Fatalf("%s: the seed: %v", row.name, err)
		}
		doc := crdt.New(crdt.WithClientID(1))
		fragment := doc.GetXmlFragment("prosemirror")
		restore := CreateStagedForTest()
		err = doc.TransactE(func(txn *crdt.Transaction) error {
			if err := Update(txn, fragment, seed); err != nil {
				return err
			}
			if row.unreadKept {
				fragment.InsertElement(txn, 1, crdt.NewYXmlElement("block_from_a_newer_build"))
			}
			return nil
		})
		restore()
		if err != nil {
			t.Fatalf("%s: write the seed: %v", row.name, err)
		}
		wanted, err := Parse(row.wanted)
		if err != nil {
			t.Fatalf("%s: the edit: %v", row.name, err)
		}
		first, keptSize := nodeSize(seed.Children[0]), 2
		if !row.unreadKept {
			keptSize = nodeSize(seed.Children[1])
		}
		sparse, err := NewSparseDocument([]Range{{From: 0, To: first}, {From: first, To: first + keptSize}})
		if err != nil {
			t.Fatalf("%s: the sparse document: %v", row.name, err)
		}
		want, err := ValidateDocument(sparse.Replacing(map[int]*Node{0: wanted.Children[0]}).doc, "the edit")
		if err != nil {
			t.Fatalf("%s: validate the edit: %v", row.name, err)
		}
		runs := []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 1}}
		err = doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocumentBlocks(txn, fragment, want.Sparse(), runs) })
		if row.refuse != errors.Is(err, ErrSchema) || !row.refuse && err != nil {
			t.Errorf("%s: UpdateDocumentBlocks answers %v; want a refusal: %t", row.name, err, row.refuse)
		}
	}
}

func TestNewBlocksKeepOnlyTheirOwnAttributes(t *testing.T) {
	t.Parallel()
	want := &Node{Type: "doc", Children: []*Node{
		{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(float64(2))}}, Children: []*Node{{Type: "text", Text: "Heading"}}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Outside"}}},
		{Type: "blockquote", Children: []*Node{
			{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("go")}}, Children: []*Node{{Type: "text", Text: "code"}}},
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Inside"}}},
		}},
	}}
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, want) }); err != nil {
		t.Fatal(err)
	}
	children := fragment.Children()
	heading := children[0].(*crdt.YXmlElement)
	paragraph := children[1].(*crdt.YXmlElement)
	quote := children[2].(*crdt.YXmlElement)
	nested := quote.Children()
	code := nested[0].(*crdt.YXmlElement)
	inside := nested[1].(*crdt.YXmlElement)
	if level, ok := heading.GetAttribute("level"); !ok || level != "2" {
		t.Fatalf("heading level = %v (held %t), want 2", level, ok)
	}
	if language, ok := code.GetAttributeValue("language"); !ok || language != "go" {
		t.Fatalf("code language = %v (held %t), want go", language, ok)
	}
	for _, row := range []struct {
		element *crdt.YXmlElement
		key     string
	}{
		{paragraph, "level"},
		{quote, "level"},
		{code, "level"},
		{inside, "level"},
		{inside, "language"},
	} {
		if value, ok := row.element.GetAttributeValue(row.key); ok {
			t.Errorf("%s inherited %s = %v from another block", row.element.NodeName, row.key, value)
		}
	}
}

func asTheLiveDocumentHoldsIt(doc *Node) *Node {
	out := *doc
	switch doc.Type {
	case "table_cell", "table_header":
		core := attrsOf[TableCellAttrs](doc.Attrs.Core)
		core.Alignment = Some(core.Alignment.Or("none"))
		out.Attrs.Core = core
	case "code_block":
		core := attrsOf[CodeBlockAttrs](doc.Attrs.Core)
		core.Language = Some(core.Language.Or(""))
		out.Attrs.Core = core
	case "image":
		core := attrsOf[ImageAttrs](doc.Attrs.Core)
		core.Title = Some(core.Title.Or(""))
		out.Attrs.Core = core
	}
	out.Children = make([]*Node, len(doc.Children))
	for index, child := range doc.Children {
		out.Children[index] = asTheLiveDocumentHoldsIt(child)
	}
	return &out
}

func TestUpdateIsNoOpForEqualTree(t *testing.T) {
	t.Parallel()
	for _, fx := range loadFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
				t.Fatalf("apply browser update: %v", err)
			}
			frag := doc.GetXmlFragment("prosemirror")
			want, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)

			doc.Transact(func(txn *crdt.Transaction) {
				err = Update(txn, frag, want)
			})
			if err != nil {
				t.Fatal(err)
			}
			after := crdt.EncodeStateAsUpdateV1(doc, nil)
			if !bytes.Equal(before, after) {
				t.Fatalf("Update wrote %d new bytes for an equal tree", len(after)-len(before))
			}
		})
	}
}

func TestUpdateEditsOnlyTheChangedRun(t *testing.T) {
	t.Parallel()
	fx := fixtureNamed(t, "marks")
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
		t.Fatalf("apply browser update: %v", err)
	}
	frag := doc.GetXmlFragment("prosemirror")
	want, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}

	first := want.Children[0].Children[0]
	if !strings.Contains(first.Text, "sentence") {
		t.Fatalf("marks fixture first run = %q, want a run containing sentence", first.Text)
	}
	first.Text = strings.Replace(first.Text, "sentence", "line", 1)
	stateVector, err := crdt.DecodeStateVectorV1(crdt.EncodeStateVectorV1(doc))
	if err != nil {
		t.Fatalf("decode state vector: %v", err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, want)
	})
	if err != nil {
		t.Fatal(err)
	}
	delta := crdt.EncodeStateAsUpdateV1(doc, stateVector)
	t.Logf("one-word update delta = %d bytes", len(delta))

	for _, mark := range []string{"proofComment", "dispatchAsk", "proofSuggestion"} {
		if bytes.Contains(delta, []byte(mark)) {
			t.Fatalf("update rewrote untouched %s formatting", mark)
		}
	}

	got, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatal("tree differs after edit")
	}
	if len(delta) > 64 {
		t.Fatalf("delta too large for a one-word edit: %d bytes", len(delta))
	}
	if !hasMark(got.Children[0], "proofComment") {
		t.Fatal("proofComment mark lost by an unrelated edit")
	}
}

func fixtureNamed(t *testing.T, name string) fixture {
	t.Helper()
	for _, fx := range loadFixtures(t) {
		if fx.Name == name {
			return fx
		}
	}
	t.Fatalf("fixture %q not found", name)
	return fixture{}
}

func hasMark(node *Node, markType string) bool {
	for _, mark := range node.Marks {
		if mark.Type == markType {
			return true
		}
	}
	for _, child := range node.Children {
		if hasMark(child, markType) {
			return true
		}
	}
	return false
}

func TestNullAttributesSurviveABrowserEdit(t *testing.T) {
	t.Parallel()
	written, err := ParseWithBlockIDs("| a | b | c |\n| --- | :---: | ---: |\n| d | e | f |\n\n```\ncode\n```\n\n![alt](src.png) tail\n", counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, written)
	})
	if err != nil {
		t.Fatal(err)
	}

	update := editWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil))
	edited := crdt.New()
	if err := crdt.ApplyUpdateV1(edited, update, nil); err != nil {
		t.Fatal(err)
	}
	tree, err := Read(edited.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := "| ax | b | c |\n| --- | :---: | ---: |\n| dy | e | f |\n\n```\ncodez\n```\n\n![alt2](src.png) tail\n"; markdown != want {
		t.Fatalf("after the browser editor's edits, the document renders %q, want %q", markdown, want)
	}
	for _, attr := range []struct {
		node, name string
		read       func(CoreAttrs) Attr[string]
	}{
		{"code_block", "language", func(core CoreAttrs) Attr[string] { return attrsOf[CodeBlockAttrs](core).Language }},
		{"image", "title", func(core CoreAttrs) Attr[string] { return attrsOf[ImageAttrs](core).Title }},
	} {
		node := firstNodeOfType(tree, attr.node)
		if node == nil {
			t.Fatalf("no %s in the edited tree", attr.node)
		}
		if value := attr.read(node.Attrs.Core); value != Null[string]() {
			t.Errorf("after the browser editor's edit, the %s's %s reads back %#v, want null", attr.node, attr.name, value)
		}
	}
}

func TestALiveNullReadsAbsentWhereTheAttributeHasNoWrittenDefault(t *testing.T) {
	const markdown = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n"
	written, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	attributes, _ := BlockTypeAttributes("ask")
	var server []string
	for _, attribute := range attributes {
		if attribute.Server {
			server = append(server, attribute.Name)
		}
	}
	for _, test := range []struct {
		name    string
		nulls   []string
		refused string
	}{
		{name: "every server attribute", nulls: server},
		{name: "an attribute with a written default", nulls: []string{"multiple"}, refused: `typed block "ask" attribute "multiple"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := crdt.New(crdt.WithClientID(1))
			frag := doc.GetXmlFragment("prosemirror")
			var err error
			doc.Transact(func(txn *crdt.Transaction) {
				if err = Update(txn, frag, written); err != nil {
					return
				}
				ask := frag.Children()[0].(*crdt.YXmlElement)
				for _, name := range test.nulls {
					ask.SetAttributeValue(txn, name, nil)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			tree, err := Read(frag)
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) {
					t.Fatalf("the live ask holding %v null reads with error %v, want it refused naming %s", test.nulls, err, test.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("the live ask holding %v null is refused: %v", test.nulls, err)
			}
			if rendered, err := Render(tree); err != nil || rendered != markdown {
				t.Fatalf("the live ask holding %v null renders %q (%v), want %q", test.nulls, rendered, err, markdown)
			}
		})
	}
}

func firstNodeOfType(node *Node, nodeType string) *Node {
	if node.Type == nodeType {
		return node
	}
	for _, child := range node.Children {
		if found := firstNodeOfType(child, nodeType); found != nil {
			return found
		}
	}
	return nil
}

func TestUpdateAppliesMarksToInsertedTextAtRunBoundary(t *testing.T) {
	t.Parallel()
	ids := counterBlockIDs()
	seed, err := ParseWithBlockIDs("A **B**\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ParseWithBlockIDs("A **XB**\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, seed)
	})
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, want)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "A **XB**\n" {
		t.Fatalf("Update() rendered %q, want %q", markdown, "A **XB**\n")
	}
	if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
		t.Fatal("y-prosemirror decoded tree differs after marked insertion")
	}
}

func TestUpdatePreservesMarksAcrossAstralEdit(t *testing.T) {
	t.Parallel()
	ids := counterBlockIDs()
	seed, err := ParseWithBlockIDs("😀 before **marked**\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ParseWithBlockIDs("😀 after **marked**\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, seed)
	})
	if err != nil {
		t.Fatal(err)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		err = Update(txn, frag, want)
	})
	if err != nil {
		t.Fatal(err)
	}
	if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
		t.Fatal("y-prosemirror decoded tree differs after astral edit")
	}
}

func TestUpdateRewritesEmojiThatShareHalfOfAPair(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ was, now string }{
		"a shared high surrogate":           {was: "before \U0001F4CA after", now: "before \U0001F4CB after"},
		"a shared low surrogate":            {was: "before \U0001F60A after", now: "before \U0001FA0A after"},
		"a run of them":                     {was: "\U0001F4CA\U0001F4CA\U0001F4CA", now: "\U0001F4CA\U0001F4CB\U0001F4CA"},
		"marked text":                       {was: "before **\U0001F4CA** after", now: "before **\U0001F4CB** after"},
		"text a split pair already damaged": {was: "\uFFFD\uFFFD PIPE", now: "\U0001F4CA PIPE"},
	} {
		t.Run(name, func(t *testing.T) {
			ids := counterBlockIDs()
			seed, err := ParseWithBlockIDs(test.was+"\n", ids)
			if err != nil {
				t.Fatal(err)
			}
			want, err := ParseWithBlockIDs(test.now+"\n", ids)
			if err != nil {
				t.Fatal(err)
			}
			doc := crdt.New(crdt.WithClientID(1))
			frag := doc.GetXmlFragment("prosemirror")
			for _, tree := range []*Node{seed, want} {
				doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, frag, tree) })
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				gotJSON, _ := got.JSON()
				t.Fatalf("Update stored %s, want %q", gotJSON, test.now)
			}
			if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
				decodedJSON, _ := decoded.JSON()
				t.Fatalf("y-prosemirror decoded %s, want %q", decodedJSON, test.now)
			}
		})
	}
}

func TestAYgoDocumentNeverHoldsInvalidUTF8Text(t *testing.T) {
	t.Parallel()
	writer := crdt.New()
	text := writer.GetText("t")
	func() {
		defer func() {
			if recover() == nil {
				t.Error("YText.Insert of invalid UTF-8 did not panic")
			}
		}()
		writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "\xff\xfe", nil) })
	}()

	writer = crdt.New()
	text = writer.GetText("t")
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "qzqz", nil) })
	update := bytes.Replace(crdt.EncodeStateAsUpdateV1(writer, nil), []byte("qzqz"), []byte{0xff, 0xfe, 0xff, 0xfe}, 1)
	if bytes.Contains(update, []byte("qzqz")) {
		t.Fatal("the update does not carry the text as one run of bytes")
	}
	if err := crdt.ApplyUpdateV1(crdt.New(), update, nil); err == nil {
		t.Error("an update carrying invalid UTF-8 text was applied")
	}
}

func TestUpdateWritesEachOfTwoMarksOfOneTypeOnOneRun(t *testing.T) {
	t.Parallel()
	bob := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}
	alice := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c2"), By: Some("user:alice")}}}
	want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "quick ", Marks: []Mark{bob}},
		{Type: "text", Text: "brown", Marks: []Mark{bob, alice}},
		{Type: "text", Text: " fox", Marks: []Mark{alice}},
	}}}}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	var err error
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, frag, want) })
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		gotJSON, _ := got.JSON()
		t.Fatalf("read back %s", gotJSON)
	}
	if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
		decodedJSON, _ := decoded.JSON()
		t.Fatalf("y-prosemirror decoded %s", decodedJSON)
	}
	before := crdt.EncodeStateAsUpdateV1(doc, nil)
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, frag, got) })
	if err != nil {
		t.Fatal(err)
	}
	if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
		t.Fatalf("Update wrote %d new bytes for an equal tree", len(after)-len(before))
	}
}
