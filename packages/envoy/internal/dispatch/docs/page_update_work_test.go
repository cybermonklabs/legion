package docs

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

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
	if got, want := markdownOf(s.srv.GetDoc(room)), markdownOf(page.doc); got != want || got == "" {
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

// paragraphsAfter is an update of client with n empty paragraphs, each right after the struct origin
// and naming no right neighbour. The first has clock.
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

// Each of the inserts passes all that follows the place that it names.
func TestAnEditThatSearchesPastTheBoundIsNotApplied(t *testing.T) {
	t.Parallel()
	const held = 5_000
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	requireSaved(t, other, "the document", docspeer.Transact(other.doc, appendParagraphs(other.doc, slices.Repeat([]string{"x"}, held)...)))
	first := crdt.ID{Client: other.doc.ClientID()}
	requireRoomHolds(t, s, room, other)

	requireSaved(t, page, "the edit within the bound", paragraphsAfter(math.MaxUint32, 0, first, 10))
	before := s.srv.GetDoc(room).StateVector()
	statuses := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(paragraphsAfter(math.MaxUint32, 10, first, maxSearched/held+10)))
	page.awaitAnsweredZero(statuses, "the edit past the bound")
	requirePageStillOpen(t, page)
	if after := s.srv.GetDoc(room).StateVector(); after[math.MaxUint32] != before[math.MaxUint32] {
		t.Fatalf("the room holds %d clocks of the refused edit's page, want %d", after[math.MaxUint32], before[math.MaxUint32])
	}
}
