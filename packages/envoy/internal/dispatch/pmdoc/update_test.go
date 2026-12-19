package pmdoc

import (
	"bytes"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// Go-authored bytes read back as the tree, and the browser editor loads them as the node it would
// author the tree as, schema defaults applied, but for the null attributes Go writes as the
// editor's own default: a table cell with no alignment holds "none", and a code block with no
// language and an image with no title, no link or no link title hold "". Go writes "none" rather
// than leaving the alignment out because a browser built before "none" was the editor's default
// reads an absent alignment as "left" and writes it back when the cell is edited.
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

// A write reads every element's attributes into one buffer it shares across the write, so a new
// block must hold its own attributes alone: none of a block written before it, nor of its parent.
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

// asTheLiveDocumentHoldsIt is doc with each table cell's null alignment written "none", and each
// code block's null language and image's null title, link and link title "".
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
		core.Link = Some(core.Link.Or(""))
		core.LinkTitle = Some(core.LinkTitle.Or(""))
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

// Every null attribute Go writes into the live document survives the browser editor: loaded as its
// sync plugin loads it, with a header cell, a body cell and a code block typed into and an image's
// alt text edited, written back as that plugin writes them, the document reads back with each
// attribute as written. The plugin writes an edited node back with the attributes the editor
// holds, schema defaults included. An edited unaligned column comes back as the live document held
// it, "none", the editor's default, which Go writes for a cell with no alignment because a browser
// built before that default reads an absent alignment as "left" and writes it back when the cell
// is edited. A code block with no language and an image with no title, no link or no link title
// come back holding "" unless the read gives "" back as null. The linked image beside the edited
// one keeps its link and link title.
func TestNullAttributesSurviveABrowserEdit(t *testing.T) {
	t.Parallel()
	written, err := ParseWithBlockIDs("| a | b | c |\n| --- | :---: | ---: |\n| d | e | f |\n\n```\ncode\n```\n\n![alt](src.png) [![x](i.png \"t\")](https://u.com \"lt\") tail\n", counterBlockIDs())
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
	if want := "| ax | b | c |\n| --- | :---: | ---: |\n| dy | e | f |\n\n```\ncodez\n```\n\n![alt2](src.png) [![x](i.png \"t\")](https://u.com \"lt\") tail\n"; markdown != want {
		t.Fatalf("after the browser editor's edits, the document renders %q, want %q", markdown, want)
	}
	for _, attr := range []struct {
		node, name string
		read       func(CoreAttrs) Attr[string]
	}{
		{"code_block", "language", func(core CoreAttrs) Attr[string] { return attrsOf[CodeBlockAttrs](core).Language }},
		{"image", "title", func(core CoreAttrs) Attr[string] { return attrsOf[ImageAttrs](core).Title }},
		{"image", "link", func(core CoreAttrs) Attr[string] { return attrsOf[ImageAttrs](core).Link }},
		{"image", "linkTitle", func(core CoreAttrs) Attr[string] { return attrsOf[ImageAttrs](core).LinkTitle }},
	} {
		node := firstNodeOfType(tree, attr.node)
		if node == nil {
			t.Fatalf("no %s in the edited tree", attr.node)
		}
		if value := attr.read(node.Attrs.Core); value != Null[string]() {
			t.Errorf("after the browser editor's edit, the %s's %s reads back %#v, want null", attr.node, attr.name, value)
		}
	}
	var linked *ImageAttrs
	Walk(tree, func(node *Node) bool {
		if _, _, isLinked := imageLink(node); isLinked {
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			linked = &image
		}
		return linked == nil
	})
	if linked == nil || linked.Link != Some("https://u.com") || linked.LinkTitle != Some("lt") || linked.Title != Some("t") {
		t.Errorf("after the browser editor's edit, the linked image reads back %#v, want its link and both titles", linked)
	}
}

// A linked image keeps its link through the live document: Update writes its `link` and
// `linkTitle` into the image element, an edit elsewhere leaves that element as it was, and the tree
// read back holds both. Removing the link through the tree writes the browser editor's "" for both,
// which reads back as none. An image element the base wrote holds neither key: it reads back as an
// image with no link, and an update of the tree read leaves it untouched.
func TestALinkedImageKeepsItsLinkThroughALiveUpdate(t *testing.T) {
	t.Parallel()
	update := func(doc *crdt.Doc, want *Node) {
		t.Helper()
		frag := doc.GetXmlFragment("prosemirror")
		var err error
		doc.Transact(func(txn *crdt.Transaction) {
			err = Update(txn, frag, want)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	imageElement := func(doc *crdt.Doc) *crdt.YXmlElement {
		t.Helper()
		var found *crdt.YXmlElement
		for _, block := range doc.GetXmlFragment("prosemirror").Children() {
			paragraph, ok := block.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			for _, child := range paragraph.Children() {
				if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "image" {
					found = element
				}
			}
		}
		if found == nil {
			t.Fatal("the live document holds no image element")
		}
		return found
	}
	read := func(doc *crdt.Doc) (*Node, string) {
		t.Helper()
		tree, err := Read(doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatal(err)
		}
		markdown, err := Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		return tree, markdown
	}

	tree, err := Parse("Intro.\n\n[![x](i.png \"t\")](https://u.com \"lt\") tail\n")
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(1))
	update(doc, tree)
	written := imageElement(doc)
	if attrs := written.GetAttributeValues(); attrs["link"] != "https://u.com" || attrs["linkTitle"] != "lt" {
		t.Fatalf("the image element holds %#v, want link https://u.com and linkTitle lt", attrs)
	}
	tree.Children[0].Children[0].Text = "Intro, edited."
	update(doc, tree)
	if imageElement(doc) != written {
		t.Error("an edit of another paragraph wrote the image element again")
	}
	if attrs := written.GetAttributeValues(); attrs["link"] != "https://u.com" || attrs["linkTitle"] != "lt" {
		t.Errorf("after an edit of another paragraph, the image element holds %#v, want its link and link title", attrs)
	}
	back, markdown := read(doc)
	if image := firstNodeOfType(back, "image"); image == nil || !holdsLinkAndTitles(image, "https://u.com", "lt", "t") {
		t.Errorf("the tree read back holds the image %#v, want its link and both titles", image)
	}
	if want := "Intro, edited.\n\n[![x](i.png \"t\")](https://u.com \"lt\") tail\n"; markdown != want {
		t.Errorf("the live document renders %q, want %q", markdown, want)
	}

	image := firstNodeOfType(tree, "image")
	core := attrsOf[ImageAttrs](image.Attrs.Core)
	core.Link, core.LinkTitle = Attr[string]{}, Attr[string]{}
	image.Attrs.Core = core
	update(doc, tree)
	if attrs := imageElement(doc).GetAttributeValues(); attrs["link"] != "" || attrs["linkTitle"] != "" {
		t.Errorf("with the link removed, the image element holds %#v, want link and linkTitle \"\", the browser editor's value for none", attrs)
	}
	back, markdown = read(doc)
	if image := firstNodeOfType(back, "image"); image == nil || holdsALink(image) {
		t.Errorf("with the link removed, the tree read back holds the image %#v, want no link and no link title", image)
	}
	if want := "Intro, edited.\n\n![x](i.png \"t\") tail\n"; markdown != want {
		t.Errorf("with the link removed, the live document renders %q, want %q", markdown, want)
	}

	plain, err := Parse("![x](i.png) tail\n")
	if err != nil {
		t.Fatal(err)
	}
	// The base wrote an image element with neither key: this one is written so by taking both off.
	base := crdt.New(crdt.WithClientID(2))
	update(base, plain)
	element := imageElement(base)
	base.Transact(func(txn *crdt.Transaction) {
		element.DeleteAttribute(txn, "link")
		element.DeleteAttribute(txn, "linkTitle")
	})
	if attrs := imageElement(base).GetAttributeValues(); attrs["link"] != nil || attrs["linkTitle"] != nil {
		t.Fatalf("the base's image element holds %#v, want neither key", attrs)
	}
	back, markdown = read(base)
	if image := firstNodeOfType(back, "image"); image == nil || holdsALink(image) {
		t.Errorf("the base's image reads back %#v, want no link and no link title", image)
	}
	if want := "![x](i.png) tail\n"; markdown != want {
		t.Errorf("the base's document renders %q, want %q", markdown, want)
	}
	before := crdt.EncodeStateAsUpdateV1(base, nil)
	update(base, back)
	if after := crdt.EncodeStateAsUpdateV1(base, nil); !bytes.Equal(before, after) {
		t.Errorf("an update of the tree read wrote %d bytes into the base's document, want none", len(after)-len(before))
	}
}

// holdsLinkAndTitles reports whether image holds link, linkTitle and title.
func holdsLinkAndTitles(image *Node, link, linkTitle, title string) bool {
	core := attrsOf[ImageAttrs](image.Attrs.Core)
	return core.Link == Some(link) && core.LinkTitle == Some(linkTitle) && core.Title == Some(title)
}

// holdsALink reports whether image holds a link or a link title: either, null or absent, is none.
func holdsALink(image *Node) bool {
	core := attrsOf[ImageAttrs](image.Attrs.Core)
	_, link := core.Link.Get()
	_, linkTitle := core.LinkTitle.Get()
	return link || linkTitle
}

// The browser editor gives an attribute pmdoc gives no written default no default either - a
// server attribute, and one it may not create yet - so a node it makes holds each such attribute
// as undefined, which y-prosemirror writes into the live document and Read reads as null: an ask
// block a browser pastes holds `state` null, although the attribute's default is `open`. Such a
// null reads as the block not holding the attribute (nullReadsAbsent), so the live tree reads and
// renders without it. A null of an attribute with a written default, an ask's `multiple`, is no
// value of it, and the read refuses it.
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

// firstNodeOfType is the first node of type in node's tree, in document order, or nil.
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

// Two emoji that share half of their UTF-16 pair are one unit apart to a diff that reads units, and
// ygo stores a Delete or Insert cut inside a pair as two U+FFFD. Each case writes the old text and
// then the new one into a ygo document and reads back what it stores, through Read and through a
// y-prosemirror decode of the whole state, as the document's readers see it.
func TestUpdateRewritesEmojiThatShareHalfOfAPair(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ was, now string }{
		"a shared high surrogate": {was: "before \U0001F4CA after", now: "before \U0001F4CB after"},
		"a shared low surrogate":  {was: "before \U0001F60A after", now: "before \U0001FA0A after"},
		"a run of them":           {was: "\U0001F4CA\U0001F4CA\U0001F4CA", now: "\U0001F4CA\U0001F4CB\U0001F4CA"},
		"marked text":             {was: "before **\U0001F4CA** after", now: "before **\U0001F4CB** after"},
		// The text a split pair left behind: ygo counts each U+FFFD as one unit, as the diff does.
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

// simpleDiff reads the text a ygo document holds as runes and counts them as ygo counts its units
// (units16). It assumes that text is valid UTF-8, which ygo keeps true at both doors: an insert of
// invalid UTF-8 panics, and an update carrying it is refused.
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

// A run carrying two comments is written as two Y attribute keys, read back as both, decoded by
// y-prosemirror as both, and rewritten as nothing.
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
