//go:build testhooks

package docs

import (
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
)

func appendParagraphs(doc *crdt.Doc, texts ...string) func(*crdt.Transaction) {
	fragment := doc.GetXmlFragment(fragmentName)
	return func(txn *crdt.Transaction) {
		for _, text := range texts {
			paragraph, content := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
			fragment.InsertElement(txn, fragment.Len(), paragraph)
			paragraph.InsertText(txn, 0, content)
			content.Insert(txn, 0, text, nil)
		}
	}
}

func requireRoomHolds(t *testing.T, s *Service, room string, page *statusFramePage) {
	t.Helper()
	if got, want := markdownIn(s.srv.GetDoc(room)), markdownIn(page.doc); got != want || got == "" {
		t.Fatalf("the room holds %d bytes and the page %d, or they differ", len(got), len(want))
	}
}

// What one message may cost (maxSplits, maxSearched) has to leave room for each of these.
func TestAPagesLongEditsAreSaved(t *testing.T) {
	t.Parallel()
	const textBytes, places = 1_000_000, 4096
	for _, c := range []struct{ name, character string }{{"ASCII", "a"}, {"Chinese", "中"}} {
		for _, backwards := range []bool{false, true} {
			name := c.name + " from the front"
			if backwards {
				name = c.name + " from the end"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s, room, writer, editor, _ := pageCheckRoom(t, "Seed.")
				characters := textBytes / len(c.character)
				requireSaved(t, writer, "the paste", docspeer.Transact(writer.doc, appendParagraphs(writer.doc, strings.Repeat(c.character, characters))))
				editor.readUntil("the pasted text", func() bool { return editor.doc.StateVector()[writer.doc.ClientID()] > 0 })

				fragment := editor.doc.GetXmlFragment(fragmentName)
				blocks := fragment.Children()
				text := blocks[len(blocks)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
				undo := crdt.NewUndoManager(editor.doc, []crdt.SharedType{fragment})
				defer undo.Destroy()
				edit := docspeer.Transact(editor.doc, func(txn *crdt.Transaction) {
					for i := range places {
						if backwards {
							i = places - 1 - i
						}
						at := i * (characters / places)
						text.Delete(txn, at, 3)
						text.Insert(txn, at, "xyz", nil)
					}
				})
				requireSaved(t, editor, "the replacement", edit)
				requireRoomHolds(t, s, room, editor)

				before := editor.doc.StateVector()
				if !undo.Undo() {
					t.Fatal("the page undid nothing")
				}
				requireSaved(t, editor, "its undo", crdt.EncodeStateAsUpdateV1(editor.doc, before))
				requireRoomHolds(t, s, room, editor)
			})
		}
	}
}

func TestALongTextWrittenOfflineIsSavedBehindWhatOthersAdded(t *testing.T) {
	t.Parallel()
	s, room, offline, others, _ := pageCheckRoom(t, "Seed.")
	written := docspeer.Transact(offline.doc, appendParagraphs(offline.doc, strings.Repeat("Written offline. ", 40_000)))
	requireSaved(t, others, "what others added", docspeer.Transact(others.doc, appendParagraphs(others.doc, slices.Repeat([]string{"Another's."}, 10_000)...)))
	offline.readUntil("what others added", func() bool { return offline.doc.StateVector()[others.doc.ClientID()] > 0 })

	requireSaved(t, offline, "the text written offline", written)
	requireRoomHolds(t, s, room, offline)
}

func paragraphsAfter(client crdt.ClientID, clock uint64, origin crdt.ID, n int) []byte {
	const typeWithOrigin, element = 0x80 | 7, 3
	enc := encoding.NewEncoder()
	for _, number := range []uint64{1, uint64(n), uint64(client), clock} {
		enc.WriteVarUint(number)
	}
	for range n {
		enc.WriteUint8(typeWithOrigin)
		enc.WriteVarUint(uint64(origin.Client))
		enc.WriteVarUint(origin.Clock)
		enc.WriteVarUint(element)
		enc.WriteVarString("paragraph")
	}
	enc.WriteVarUint(0)
	return slices.Clone(enc.Bytes())
}

func requirePastWorkRefused(t *testing.T, s *Service, room string, page *statusFramePage, edit []byte, from uint64) {
	t.Helper()
	waitForLandedAppends(t, s, room)
	before, rows := markdownIn(s.srv.GetDoc(room)), storedRows(t, s.store, room)
	client := slices.Collect(maps.Keys(clockRangesOf(mustInsertedRanges(t, edit))))[0]
	refusal := [][2]uint64{{uint64(client), from}}
	page.sendSync(ygsync.EncodeUpdate(edit))
	page.readUntil("the close after the edit past the bound", func() bool { return page.ended != nil })
	requireSizeClose(t, page, "the edit past the bound", contracts.DocumentUpdateRefusedCloseReason, refusal)
	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{client: from})

	again := dialWritableStatusFramePage(t, page.serverURL, room)
	again.handshake()
	again.sendSync(ygsync.EncodeUpdate(edit))
	again.readUntil("the close after the same edit", func() bool { return again.ended != nil })
	requireSizeClose(t, again, "the same edit", contracts.DocumentUpdateRefusedCloseReason, refusal)
	if after := markdownIn(s.srv.GetDoc(room)); after != before {
		t.Fatalf("the refused edit changed the document's text: %d bytes before it, %d after", len(before), len(after))
	}
	requireRowsAsStored(t, s.store, room, rows)

	next := dialWritableStatusFramePage(t, page.serverURL, room)
	next.handshake()
	requireSaved(t, next, "the next edit", docspeer.Transact(next.doc, appendParagraphs(next.doc, "Typed after the refusal.")))
	requireRoomHolds(t, s, room, next)
	if text := markdownIn(s.srv.GetDoc(room)); !strings.Contains(text, "Typed after the refusal.") {
		t.Fatalf("the document of %d bytes lacks the text typed after the refusal", len(text))
	}
}

func mustInsertedRanges(t *testing.T, update []byte) []guardedRange {
	t.Helper()
	ranges, err := insertedRanges(update)
	if err != nil {
		t.Fatal(err)
	}
	return ranges
}

// A page that was away sends all that it did in one message.
func TestAWordDeletedInEveryParagraphIsSavedWithTheTextTypedAfterIt(t *testing.T) {
	t.Parallel()
	const paragraphs = 25_000
	s, room, writer, editor, _ := pageCheckRoom(t, "Seed.")
	requireSaved(t, writer, "the document", docspeer.Transact(writer.doc, appendParagraphs(writer.doc, slices.Repeat([]string{"one two three"}, paragraphs)...)))
	editor.readUntil("the document", func() bool { return editor.doc.StateVector()[writer.doc.ClientID()] > 0 })
	blocks := editor.doc.GetXmlFragment(fragmentName).Children()
	typed := appendParagraphs(editor.doc, "Typed after the deletion.")
	requireSaved(t, editor, "the deletion and the text typed after it", docspeer.Transact(editor.doc, func(txn *crdt.Transaction) {
		for _, block := range blocks[len(blocks)-paragraphs:] {
			block.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText).Delete(txn, 4, 4)
		}
		typed(txn)
	}))
	requireRoomHolds(t, s, room, editor)
	text := markdownIn(s.srv.GetDoc(room))
	if left := strings.Count(text, "one three"); left != paragraphs || !strings.Contains(text, "Typed after the deletion.") {
		t.Fatalf("the document of %d bytes has %d paragraphs without the word, want %d and the text typed after the deletion", len(text), left, paragraphs)
	}
}

func TestAWordReplacedInTooManyParagraphsIsRefusedAndTheNextEditSaved(t *testing.T) {
	t.Parallel()
	const paragraphs = 40_000
	s, room, writer, editor, _ := pageCheckRoom(t, "Seed.")
	requireSaved(t, writer, "the document", docspeer.Transact(writer.doc, appendParagraphs(writer.doc, slices.Repeat([]string{"one two three"}, paragraphs)...)))
	editor.readUntil("the document", func() bool { return editor.doc.StateVector()[writer.doc.ClientID()] > 0 })
	blocks := editor.doc.GetXmlFragment(fragmentName).Children()
	requirePastWorkRefused(t, s, room, editor, docspeer.Transact(editor.doc, func(txn *crdt.Transaction) {
		for _, block := range blocks[len(blocks)-paragraphs:] {
			text := block.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
			text.Delete(txn, 4, 3)
			text.Insert(txn, 4, "2", nil)
		}
	}), 0)
}

// Each of the inserts passes all that follows the place that it names.
func TestAnEditThatSearchesPastTheBoundIsRefusedAndTheNextEditSaved(t *testing.T) {
	t.Parallel()
	const held = 5_000
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	requireSaved(t, other, "the document", docspeer.Transact(other.doc, appendParagraphs(other.doc, slices.Repeat([]string{"x"}, held)...)))
	first := crdt.ID{Client: other.doc.ClientID()}
	requireRoomHolds(t, s, room, other)

	requireSaved(t, page, "the edit within the bound", paragraphsAfter(math.MaxUint32, 0, first, 10))
	requirePastWorkRefused(t, s, room, page, paragraphsAfter(math.MaxUint32, 10, first, maxSearched/held+10), 10)
}
