package pmdoc

import (
	"bytes"
	"fmt"
	"reflect"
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
// the parse (Update). Both matches leave the labels out (derivedAttrs), and keep the rest. A page
// also writes the editor's own marks into the text a person types, flags or approves there, which
// no markdown carries either: Update's match leaves those out too (matchedMark), while a text it
// rewrites takes the write's marks.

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

			assertDeletedAlone(t, before, elementReadings(frag), alpha)
		})
	}
}

// A person's typing carries the editor's authorship mark, proofAuthored, which a page's
// y-prosemirror writes as a format around the typed run and which no markdown writes, so the nested
// item's text is split into runs by it where the tree a markdown write parses holds one run for
// each mark the markdown writes. The write that drops the item's first paragraph still deletes that
// paragraph's element alone, and every other element keeps its text, its block ID and its runs,
// the typed ones with their proofAuthored. A match that compared that mark, or the run boundaries
// it alone makes, kept neither the nested list nor BRAVO from the right, and Update rewrote ALPHA's
// element to read BRAVO and deleted BRAVO's, as it did when it compared the labels.
func TestAMarkdownWriteKeepsTheTypedTextOfTheItemAfterTheDroppedParagraph(t *testing.T) {
	t.Parallel()
	for _, kind := range derivedLabelKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			doc, frag, _ := pageLabelledList(t, "Intro\n\n- "+kind.box+"ALPHA\n\n  BRAVO\n\n  1. CHARLIE **DELTA**\n")
			charlie := onlyText(t, paragraphElement(t, elementReadings(frag), "CHARLIE DELTA"))
			// A person types a word after CHARLIE, inside the plain run, and a letter after DELTA,
			// inside the bold one.
			typeAsAPerson(doc, charlie, len16("CHARLIE"), " ECHO")
			typeAsAPerson(doc, charlie, len16("CHARLIE ECHO DELTA"), "S")
			typed := charlie.ToDelta()
			if len(typed) != 5 || !holdsMark(typed, "proofAuthored") {
				t.Fatalf("the nested item's text is %v after the typing, want CHARLIE, ECHO, the space, DELTA and S in runs of their own, ECHO and S under proofAuthored", typed)
			}
			live, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			markdown := markdownWithout(t, frag, "ALPHA")
			before := elementReadings(frag)
			alpha := paragraphElement(t, before, "ALPHA")
			alphaText := onlyText(t, alpha)
			texts := textDeltas(frag)

			next, err := ParseForWrite(markdown, live)
			if err != nil {
				t.Fatalf("ParseForWrite of\n%s: %v", markdown, err)
			}
			writeUpdate(t, doc, frag, next)

			assertDeletedAlone(t, before, elementReadings(frag), alpha)
			after := textDeltas(frag)
			for text, was := range texts {
				if text == alphaText {
					continue
				}
				if now, kept := after[text]; !kept {
					t.Errorf("the write deleted the text %v; want every text but ALPHA's kept", was)
				} else if !reflect.DeepEqual(now, was) {
					t.Errorf("the write changed the text %v to %v; want it as it was, its runs and marks with it", was, now)
				}
			}
		})
	}
}

// The rule's edge: a markdown write that changes a paragraph's words rewrites that paragraph's
// text, and the text takes the write's marks, every mark compared, as it did before the match left
// the editor's marks out, so the proofAuthored on what a person typed there is gone, since no
// markdown carries it. The paragraph beside it, whose words the write leaves as they were, keeps
// its element, its block ID, its runs and every mark on them: what a person typed, flagged and
// approved there.
func TestAMarkdownWriteDropsTheEditorsMarksOfTheParagraphItChangesAlone(t *testing.T) {
	t.Parallel()
	parsed, err := Parse("ONE\n\nTWO\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, _ := writeLiveDocument(t, parsed)
	written := elementReadings(frag)
	oneText := onlyText(t, paragraphElement(t, written, "ONE"))
	twoText := onlyText(t, paragraphElement(t, written, "TWO"))
	typeAsAPerson(doc, oneText, len16("ONE"), " KEPT")
	typeAsAPerson(doc, twoText, len16("TWO"), " TYPED")
	doc.Transact(func(txn *crdt.Transaction) {
		// A person flags and approves ONE in the editor.
		oneText.Format(txn, 0, len16("ONE"), crdt.Attributes{
			"proofFlagged":  map[string]any{"by": "human:alice", "id": "flag-1"},
			"proofApproved": map[string]any{"by": "human:alice", "id": "approval-1"},
		})
	})
	kept := oneText.ToDelta()
	for _, markType := range []string{"proofAuthored", "proofFlagged", "proofApproved"} {
		if !holdsMark(kept, markType) {
			t.Fatalf("ONE's text holds no %s before the write: %v", markType, kept)
		}
	}
	if typed := twoText.ToDelta(); !holdsMark(typed, "proofAuthored") {
		t.Fatalf("TWO's text holds no proofAuthored before the write: %v", typed)
	}
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(live)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "ONE KEPT\n\nTWO TYPED\n" {
		t.Fatalf("the document renders %q, want the typed words and none of the editor's marks", markdown)
	}
	before := elementReadings(frag)
	one := paragraphElement(t, before, "ONE KEPT")

	edited := strings.Replace(markdown, "TWO TYPED", "TWO TYPED AGAIN", 1)
	next, err := ParseForWrite(edited, live)
	if err != nil {
		t.Fatalf("ParseForWrite of\n%s: %v", edited, err)
	}
	writeUpdate(t, doc, frag, next)

	after := elementReadings(frag)
	if now, held := after[one]; !held || now != before[one] {
		t.Errorf("the paragraph whose words the write left as they were reads %s after it, was %s; want its element kept as it was", now, before[one])
	}
	if now := oneText.ToDelta(); !reflect.DeepEqual(now, kept) {
		t.Errorf("ONE's text is %v after the write, was %v; want its runs and marks kept", now, kept)
	}
	changed := onlyText(t, paragraphElement(t, after, "TWO TYPED AGAIN"))
	if delta := changed.ToDelta(); holdsMark(delta, "proofAuthored") {
		t.Errorf("the paragraph whose words the write changed still holds the editor's proofAuthored: %v; want the write's marks alone", delta)
	}
}

// A markdown write that changes only a heading's level changes that block, so the heading keeps
// its element and takes the new level, and its text takes the write's marks: the editor's
// proofAuthored, proofFlagged and proofApproved on it are gone, as a block the write changes loses
// them. The paragraph beside it, which the write leaves as it was, keeps its element, its block ID
// and every mark.
func TestAMarkdownWriteThatChangesOnlyAHeadingsLevelDropsTheEditorsMarksOfItsText(t *testing.T) {
	t.Parallel()
	assertAttributeWriteDropsEditorMarks(t, "# SAME\n\nBESIDE\n", "heading", "# SAME", "## SAME", "level", "2")
}

// A markdown write that changes only a code block's language changes that block, so the code block
// keeps its element and takes the new language, and its text takes the write's marks: the editor's
// marks on it are gone, as a block the write changes loses them. The paragraph beside it keeps its
// element, its block ID and every mark.
func TestAMarkdownWriteThatChangesOnlyACodeBlocksLanguageDropsTheEditorsMarksOfItsText(t *testing.T) {
	t.Parallel()
	assertAttributeWriteDropsEditorMarks(t, "```go\nSAME\n```\n\nBESIDE\n", "code_block", "```go", "```js", "language", "js")
}

// A markdown write that changes the paragraphs before and after one it leaves as it was reaches
// that paragraph in Update's loop, after the one before it, rather than in a scan: it still keeps
// that paragraph's element, its block ID, its runs and every one of the editor's marks on it, as
// the scans keep a block the write leaves as it was.
func TestAMarkdownWriteThatChangesTheParagraphsAroundOneKeepsTheEditorsMarksOfThatOne(t *testing.T) {
	t.Parallel()
	parsed, err := Parse("ONE\n\nTWO\n\nTHREE\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, _ := writeLiveDocument(t, parsed)
	twoText := onlyText(t, paragraphElement(t, elementReadings(frag), "TWO"))
	markAsAPerson(doc, twoText, " KEPT")
	kept := twoText.ToDelta()
	for _, markType := range editorMarkTypes {
		if !holdsMark(kept, markType) {
			t.Fatalf("TWO's text holds no %s before the write: %v", markType, kept)
		}
	}
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(live)
	if err != nil {
		t.Fatal(err)
	}
	if rendered != "ONE\n\nTWO KEPT\n\nTHREE\n" {
		t.Fatalf("the document renders %q, want the typed words and none of the editor's marks", rendered)
	}
	before := elementReadings(frag)
	two := paragraphElement(t, before, "TWO KEPT")

	edited := "ONE CHANGED\n\nTWO KEPT\n\nTHREE CHANGED\n"
	next, err := ParseForWrite(edited, live)
	if err != nil {
		t.Fatalf("ParseForWrite of\n%s: %v", edited, err)
	}
	writeUpdate(t, doc, frag, next)

	after := elementReadings(frag)
	if now, held := after[two]; !held || now != before[two] {
		t.Errorf("the paragraph the write left as it was reads %s after it, was %s; want its element kept as it was", now, before[two])
	}
	if now := twoText.ToDelta(); !reflect.DeepEqual(now, kept) {
		t.Errorf("TWO's text is %v after the write, was %v; want its runs and marks kept", now, kept)
	}
	paragraphElement(t, after, "ONE CHANGED")
	paragraphElement(t, after, "THREE CHANGED")
}

// editorMarkTypes are the marks the browser editor writes on what a person types, flags and
// approves, which no markdown carries.
var editorMarkTypes = []string{"proofAuthored", "proofFlagged", "proofApproved"}

// assertAttributeWriteDropsEditorMarks writes markdown, a block of type block reading SAME and a
// paragraph reading BESIDE, as the server writes it, and then, as a person in the browser, types a
// word at the end of each and flags and approves each one's first word. It writes the document's
// markdown with from replaced by to, which changes only the block's attribute attr, over it, and
// fails t unless the block keeps its element, holds attr written and none of the editor's marks,
// and the paragraph keeps its element, its block ID, its runs and its marks.
func assertAttributeWriteDropsEditorMarks(t *testing.T, markdown, block, from, to, attr, written string) {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc, frag, _ := writeLiveDocument(t, parsed)
	seeded := elementReadings(frag)
	changed := onlyElement(t, seeded, block)
	changedText := onlyText(t, changed)
	besideText := onlyText(t, paragraphElement(t, seeded, "BESIDE"))
	markAsAPerson(doc, changedText, " TYPED")
	markAsAPerson(doc, besideText, " KEPT")
	kept := besideText.ToDelta()
	for _, markType := range editorMarkTypes {
		if typed := changedText.ToDelta(); !holdsMark(typed, markType) || !holdsMark(kept, markType) {
			t.Fatalf("before the write the %s's text is %v and BESIDE's %v, want each holding %s", block, typed, kept, markType)
		}
	}
	live, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(live)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(rendered, from, to, 1)
	if edited == rendered {
		t.Fatalf("the document renders\n%s\nholding no %q", rendered, from)
	}
	before := elementReadings(frag)
	beside := paragraphElement(t, before, "BESIDE KEPT")

	next, err := ParseForWrite(edited, live)
	if err != nil {
		t.Fatalf("ParseForWrite of\n%s: %v", edited, err)
	}
	writeUpdate(t, doc, frag, next)

	after := elementReadings(frag)
	now, held := after[changed]
	if !held {
		t.Fatalf("the write replaced the %s element of %s; want it kept and updated", block, before[changed])
	}
	t.Logf("the %s was %s and is %s after the write", block, before[changed], now)
	if now.text != before[changed].text || now.blockID == "" {
		t.Errorf("the %s reads %s after the write, was %s; want its words under a block ID", block, now, before[changed])
	}
	if got := fmt.Sprint(changed.GetAttributeValues()[attr]); got != written {
		t.Errorf("the %s holds %s %s after the write, want %s", block, attr, got, written)
	}
	text := onlyText(t, changed).ToDelta()
	for _, markType := range editorMarkTypes {
		if holdsMark(text, markType) {
			t.Errorf("the %s whose %s the write changed still holds the editor's %s: %v; want the write's marks alone", block, attr, markType, text)
		}
	}
	if now, held := after[beside]; !held || now != before[beside] {
		t.Errorf("the paragraph the write left as it was reads %s after it, was %s; want its element kept as it was", now, before[beside])
	}
	if now := besideText.ToDelta(); !reflect.DeepEqual(now, kept) {
		t.Errorf("BESIDE's text is %v after the write, was %v; want its runs and marks kept", now, kept)
	}
}

// markAsAPerson types words at the end of text as a person does in the browser (typeAsAPerson),
// and flags and approves the text it held before them, as the editor writes those marks: a format
// of each over that text.
func markAsAPerson(doc *crdt.Doc, text *crdt.YXmlText, words string) {
	held := text.Len()
	typeAsAPerson(doc, text, held, words)
	doc.Transact(func(txn *crdt.Transaction) {
		text.Format(txn, 0, held, crdt.Attributes{
			"proofFlagged":  map[string]any{"by": "human:alice", "id": "flag-1"},
			"proofApproved": map[string]any{"by": "human:alice", "id": "approval-1"},
		})
	})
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

// assertDeletedAlone fails t unless after, the readings of a document after a write, holds every
// element before held but deleted, each as it was, and no element before did not hold.
func assertDeletedAlone(t *testing.T, before, after map[*crdt.YXmlElement]elementReading, deleted *crdt.YXmlElement) {
	t.Helper()
	if now, kept := after[deleted]; kept {
		t.Errorf("the element of %s is still in the document, reading %s; want it deleted", before[deleted], now)
	}
	for element, was := range before {
		if element == deleted {
			continue
		}
		if now, kept := after[element]; !kept {
			t.Errorf("the write deleted the element of %s; want only that of %s deleted", was, before[deleted])
		} else if now != was {
			t.Errorf("the write changed the element of %s to %s; want it as it was", was, now)
		}
	}
	for element, now := range after {
		if _, was := before[element]; !was {
			t.Errorf("the write inserted an element, %s; want none inserted", now)
		}
	}
}

// onlyText is the one child of element, a text.
func onlyText(t *testing.T, element *crdt.YXmlElement) *crdt.YXmlText {
	t.Helper()
	children := element.Children()
	if len(children) != 1 {
		t.Fatalf("the %s element holds %d children, want one text", element.NodeName, len(children))
	}
	text, ok := children[0].(*crdt.YXmlText)
	if !ok {
		t.Fatalf("the %s element holds a %T, want a text", element.NodeName, children[0])
	}
	return text
}

// typeAsAPerson writes words into text at index, in one transaction of doc, as a page's
// y-prosemirror writes what a person types there: under the marks of the run before index, and
// under the editor's authorship mark, proofAuthored, with its author and no id, as a format around
// the typed run.
func typeAsAPerson(doc *crdt.Doc, text *crdt.YXmlText, index int, words string) {
	attributes := crdt.Attributes{"proofAuthored": map[string]any{"by": "human:alice", "id": nil}}
	offset := 0
	for _, operation := range text.ToDelta() {
		run, _ := operation.Insert.(string)
		if offset < index && index <= offset+len16(run) {
			for key, value := range operation.Attributes {
				attributes[key] = value
			}
		}
		offset += len16(run)
	}
	doc.Transact(func(txn *crdt.Transaction) {
		text.Insert(txn, index, words, attributes)
	})
}

// textDeltas is the delta of every text frag holds, each by the text itself, so the deltas after
// a write tell the texts it kept, and the runs and marks each holds, from the ones it replaced.
func textDeltas(frag *crdt.YXmlFragment) map[*crdt.YXmlText][]crdt.Delta {
	deltas := make(map[*crdt.YXmlText][]crdt.Delta)
	var walk func(parent *crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			switch child := child.(type) {
			case *crdt.YXmlText:
				deltas[child] = child.ToDelta()
			case *crdt.YXmlElement:
				walk(&child.YXmlFragment)
			}
		}
	}
	walk(frag)
	return deltas
}

// holdsMark reports whether a run of delta carries a mark of markType.
func holdsMark(delta []crdt.Delta, markType string) bool {
	for _, operation := range delta {
		for key := range operation.Attributes {
			if yattrToMarkName(key) == markType {
				return true
			}
		}
	}
	return false
}
