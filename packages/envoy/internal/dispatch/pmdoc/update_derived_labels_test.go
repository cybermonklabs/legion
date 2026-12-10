package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// The server stores every list item labelled "•" and typed "bullet", ordered or not
// (tightListItemCore), and a page's list plugin relabels an ordered list's items "1." and
// "ordered" at its first caret move or edit, which its y-prosemirror writes into the live
// document. A markdown write parses every item as "•" and "bullet" again. These tests run a
// markdown write's production path over such a document: the tree read from the fragment, the
// parse over it (ParseForWrite), which carries block IDs from it (carryBlockIDs), and the write of
// the parse (Update). Both matches leave the labels out (derivedAttrs), and keep the rest.

// derivedLabelKinds are the kinds of the list item the tests write: plain, and a task item
// checked and unchecked, by the box its first line opens with.
var derivedLabelKinds = []struct{ name, box string }{
	{name: "plain"},
	{name: "checked", box: "[x] "},
	{name: "unchecked", box: "[ ] "},
}

// A write of the document's markdown without the item's first paragraph, beside a nested ordered
// list whose labels a page wrote, deletes that paragraph's element and nothing else: every other
// element keeps its Yjs item, its text and its block ID, so BRAVO's element, which a word a page
// types into BRAVO meanwhile lands in, is still BRAVO's. A match that compared the labels kept
// neither the nested list nor BRAVO from the right: the carrier gave the parsed BRAVO a fresh id,
// and Update rewrote ALPHA's element to read BRAVO and deleted BRAVO's.
func TestAMarkdownWriteDroppingAParagraphBesideAnOrderedListDeletesThatElementAlone(t *testing.T) {
	t.Parallel()
	for _, kind := range derivedLabelKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			doc, frag, live := pageLabelledList(t, "Intro\n\n- "+kind.box+"ALPHA\n\n  BRAVO\n\n  1. CHARLIE **DELTA**\n")
			markdown := markdownWithout(t, frag, "ALPHA")
			before := elementReadings(frag)
			alpha := paragraphElement(t, before, "ALPHA")

			next, err := ParseForWrite(markdown, live)
			if err != nil {
				t.Fatalf("ParseForWrite of\n%s: %v", markdown, err)
			}
			writeUpdate(t, doc, frag, next)

			after := elementReadings(frag)
			if now, kept := after[alpha]; kept {
				t.Errorf("ALPHA's element is still in the document, reading %s; want it deleted", now)
			}
			for element, was := range before {
				if element == alpha {
					continue
				}
				if now, kept := after[element]; !kept {
					t.Errorf("the write deleted the element of %s; want only ALPHA's deleted", was)
				} else if now != was {
					t.Errorf("the write changed the element of %s to %s; want it as it was", was, now)
				}
			}
			for element, now := range after {
				if _, was := before[element]; !was {
					t.Errorf("the write inserted an element, %s; want none inserted", now)
				}
			}
		})
	}
}

// A write of the document's markdown as it stands, over a nested ordered list whose labels a page
// wrote, writes nothing at all: the labels it parses ("•", "bullet") differ from the live ones
// alone, so neither the carrier nor Update counts the list as changed, and Update writes no
// derived attribute on an element it matches. Every block keeps its block ID.
func TestAMarkdownWriteThatChangesNothingButAListItemsLabelsWritesNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range derivedLabelKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			doc, frag, live := pageLabelledList(t, "Intro\n\n- "+kind.box+"ALPHA\n\n  BRAVO\n\n  1. CHARLIE **DELTA**\n")
			markdown, err := Render(live)
			if err != nil {
				t.Fatal(err)
			}

			next, err := ParseForWrite(markdown, live)
			if err != nil {
				t.Fatalf("ParseForWrite of\n%s: %v", markdown, err)
			}
			if got, want := blockIDsOf(next), blockIDsOf(live); !slices.Equal(got, want) {
				t.Errorf("the parse over the live tree holds block IDs %q, want every live block's %q", got, want)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			writeUpdate(t, doc, frag, next)
			if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
				t.Errorf("the write of the unchanged markdown changed the document (%d bytes of state, then %d); want no update", len(before), len(after))
			}
			read, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := blockIDsOf(read), blockIDsOf(live); !slices.Equal(got, want) {
				t.Errorf("after the write the blocks hold IDs %q, want live's %q", got, want)
			}
		})
	}
}

// A control, which holds without the labels left out too: a list item's checked state is no
// derived attribute, so a markdown write that ticks one nested item's box keeps that item's element
// and writes its checked, and leaves every other element as it was. A heading's id is none either:
// a heading whose words the write changes takes the id the write's tree gives it, in place of the
// one a page slugged from its old words, and a fresh block ID, as a changed leaf does.
func TestTheCarrierKeepsComparingAListItemsCheckedState(t *testing.T) {
	t.Parallel()
	doc, frag, _ := pageLabelledList(t, "## Plan\n\n- ALPHA\n\n  BRAVO\n\n  1. [ ] CHARLIE **DELTA**\n  2. [ ] ECHO\n")
	before := elementReadings(frag)
	heading := onlyElement(t, before, "heading")
	doc.Transact(func(txn *crdt.Transaction) {
		// The id Milkdown's syncHeadingIdPlugin slugs from the heading's words as a page loads it.
		heading.SetAttributeValue(txn, "id", "plan")
	})
	charlie := listItemElement(t, before, "CHARLIE DELTA")
	echo := listItemElement(t, before, "ECHO")
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}

	edited, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	Walk(edited, func(node *Node) bool {
		switch {
		case node.Type == "list_item" && TextContent(node) == "CHARLIE DELTA":
			core := attrsOf[ListItemAttrs](node.Attrs.Core)
			core.Checked = Some(true)
			node.Attrs.Core = core
		case node.Type == "text" && node.Text == "Plan":
			node.Text = "Schedule"
		}
		return true
	})
	markdown, err := Render(edited)
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseForWrite(markdown, live)
	if err != nil {
		t.Fatalf("ParseForWrite of\n%s: %v", markdown, err)
	}
	writeUpdate(t, doc, frag, next)

	after := elementReadings(frag)
	for element, was := range before {
		if element == heading {
			continue
		}
		if now, kept := after[element]; !kept {
			t.Errorf("the write deleted the element of %s; want every element but the heading's kept as it was", was)
		} else if now != was {
			t.Errorf("the write changed the element of %s to %s; want it as it was", was, now)
		}
	}
	if checked := charlie.GetAttributeValues()["checked"]; checked != true {
		t.Errorf("CHARLIE DELTA's item holds checked %v after the write that ticks its box, want true", checked)
	}
	if checked := echo.GetAttributeValues()["checked"]; checked != false {
		t.Errorf("ECHO's item holds checked %v after a write that leaves its box empty, want false", checked)
	}
	written := onlyElement(t, after, "heading")
	if id := written.GetAttributeValues()["id"]; id == "plan" {
		t.Errorf("the heading whose words changed still holds the id %q a page slugged from its old words, want the write's", id)
	}
	if now, was := after[written], before[heading]; now.text != "Schedule" || now.blockID == "" || now.blockID == was.blockID {
		t.Errorf("the heading after the write is %s, was %s; want it reading Schedule under a fresh block ID", now, was)
	}
}

// pageLabelledList writes markdown into a fresh document as the server writes it (Parse, then
// Update), every list item labelled "•" and typed "bullet", and then labels every ordered list's
// items as a page writes them (labelOrderedItemsAsAPage). It returns the document, its fragment and
// the tree read back from it, as a room holds it.
func pageLabelledList(t *testing.T, markdown string) (*crdt.Doc, *crdt.YXmlFragment, *Node) {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, _ := writeLiveDocument(t, parsed)
	if labelled := labelOrderedItemsAsAPage(doc, frag); labelled == 0 {
		t.Fatalf("no ordered list item of\n%s took another label, want each relabelled", markdown)
	}
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	return doc, frag, live
}

// labelOrderedItemsAsAPage writes, in one transaction of doc, the labels Milkdown's
// syncListOrderPlugin gives every item of an ordered list at a page's first caret move or edit, as
// the page's y-prosemirror writes them: the item's label set to its number, from the list's order
// on, and its list type to "ordered", one attribute set each where the item holds another value.
// It answers how many attributes it set.
func labelOrderedItemsAsAPage(doc *crdt.Doc, frag *crdt.YXmlFragment) int {
	set := 0
	doc.Transact(func(txn *crdt.Transaction) {
		set = labelOrderedItems(txn, frag)
	})
	return set
}

func labelOrderedItems(txn *crdt.Transaction, parent *crdt.YXmlFragment) int {
	set := 0
	for _, child := range parent.Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		if element.NodeName == "ordered_list" {
			start := 1
			if order, ok := coreNumber(element.GetAttributeValues()["order"]); ok {
				start = int(order)
			}
			for index, item := range element.Children() {
				item := item.(*crdt.YXmlElement)
				held := item.GetAttributeValues()
				if label := fmt.Sprintf("%d.", start+index); held["label"] != label {
					item.SetAttributeValue(txn, "label", label)
					set++
				}
				if held["listType"] != "ordered" {
					item.SetAttributeValue(txn, "listType", "ordered")
					set++
				}
			}
		}
		set += labelOrderedItems(txn, &element.YXmlFragment)
	}
	return set
}

// elementReading is what an element holds of its own: its type, the text of its own text
// children, and its block ID.
type elementReading struct {
	name, text, blockID string
}

func (r elementReading) String() string {
	return fmt.Sprintf("%s %q (%s)", r.name, r.text, r.blockID)
}

// elementReadings is every element frag holds, each by the element itself, so the readings after
// a write tell the elements it kept, which are the same elements, from the ones it deleted or
// inserted.
func elementReadings(frag *crdt.YXmlFragment) map[*crdt.YXmlElement]elementReading {
	readings := make(map[*crdt.YXmlElement]elementReading)
	var walk func(parent *crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			var text strings.Builder
			for _, inner := range element.Children() {
				if run, ok := inner.(*crdt.YXmlText); ok {
					text.WriteString(run.ToString())
				}
			}
			id, _ := element.GetAttributeValues()[BlockIDAttr].(string)
			readings[element] = elementReading{name: element.NodeName, text: text.String(), blockID: id}
			walk(&element.YXmlFragment)
		}
	}
	walk(frag)
	return readings
}

// paragraphElement is the one paragraph element of readings that reads words.
func paragraphElement(t *testing.T, readings map[*crdt.YXmlElement]elementReading, words string) *crdt.YXmlElement {
	t.Helper()
	var found []*crdt.YXmlElement
	for element, reading := range readings {
		if reading.name == "paragraph" && reading.text == words {
			found = append(found, element)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the document holds %d paragraphs reading %q, want 1", len(found), words)
	}
	return found[0]
}

// listItemElement is the list item element of readings whose first child is the paragraph that
// reads words.
func listItemElement(t *testing.T, readings map[*crdt.YXmlElement]elementReading, words string) *crdt.YXmlElement {
	t.Helper()
	paragraph := paragraphElement(t, readings, words)
	for element, reading := range readings {
		if reading.name != "list_item" {
			continue
		}
		if children := element.Children(); len(children) > 0 && children[0] == crdt.XMLNode(paragraph) {
			return element
		}
	}
	t.Fatalf("no list item of the document opens with the paragraph reading %q", words)
	return nil
}

// onlyElement is the one element of type name in readings.
func onlyElement(t *testing.T, readings map[*crdt.YXmlElement]elementReading, name string) *crdt.YXmlElement {
	t.Helper()
	var found []*crdt.YXmlElement
	for element, reading := range readings {
		if reading.name == name {
			found = append(found, element)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the document holds %d %s elements, want 1", len(found), name)
	}
	return found[0]
}

// markdownWithout is the markdown of the document frag holds with the paragraph that reads words
// left out, as an agent writes the whole document back with that paragraph dropped.
func markdownWithout(t *testing.T, frag *crdt.YXmlFragment, words string) string {
	t.Helper()
	tree, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if !dropParagraph(tree, words) {
		t.Fatalf("the document holds no paragraph reading %q", words)
	}
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

func dropParagraph(node *Node, words string) bool {
	for index, child := range node.Children {
		if child.Type == "paragraph" && TextContent(child) == words {
			node.Children = slices.Delete(node.Children, index, index+1)
			return true
		}
		if dropParagraph(child, words) {
			return true
		}
	}
	return false
}
