//go:build testhooks

package docs

import (
	"context"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestADeletionPastTheBoundIsNotConfirmedAndComesAgain(t *testing.T) {
	t.Parallel()
	s, room, page, other, logs := pageCheckRoom(t, "Seed.")
	requireSaved(t, other, "the document", docspeer.Transact(other.doc, appendParagraphs(other.doc, slices.Repeat([]string{"one two three"}, 3)...)))
	page.readUntil("the document", func() bool { return page.doc.StateVector()[other.doc.ClientID()] > 0 })
	waitForLandedAppends(t, s, room)
	live, rows := s.srv.GetDoc(room), storedRows(t, s.store, room)
	tight := func(any) crdt.ApplyBudget { return crdt.ApplyBudget{Decoded: -1, Structs: -1, Bytes: -1, Split: 2} }
	live.SetApplyBudget(tight)
	requireUnconfirmed := func(page *statusFramePage, messages int) {
		t.Helper()
		if last := page.statuses[len(page.statuses)-1]; last != 0 || page.ended != nil || len(page.stateless) != 0 {
			t.Fatalf("the deletion was answered %d with the messages %q and the end %v, want 0 alone", last, page.stateless, page.ended)
		}
		if left := strings.Count(markdownIn(live), "one two three"); left != 3 {
			t.Fatalf("%d paragraphs still have their word, want all 3", left)
		}
		lines := logs.Lines("dispatch: a page's document update is not confirmed")
		if strings.Count(lines, "is not confirmed") != messages || strings.Count(lines, room) != messages {
			t.Fatalf("the log names the document for other than %d messages: %s", messages, lines)
		}
	}

	blocks := page.doc.GetXmlFragment(fragmentName).Children()[1:4]
	deleteInEach := func(at, length int) func(*crdt.Transaction) {
		return func(txn *crdt.Transaction) {
			for _, block := range blocks {
				block.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText).Delete(txn, at, length)
			}
		}
	}
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(docspeer.Transact(page.doc, deleteInEach(4, 4))))
	page.readUntil("the answer to the deletion", func() bool { return len(page.statuses) > answered })
	requireUnconfirmed(page, 1)
	waitForLandedAppends(t, s, room)
	requireRowsAsStored(t, s.store, room, rows)

	requireSaved(t, page, "the text typed after the deletion", docspeer.Transact(page.doc, appendParagraphs(page.doc, "Typed after the deletion.")))
	if text := markdownIn(live); !strings.Contains(text, "Typed after the deletion.") {
		t.Fatalf("the document lacks the text typed after the deletion: %q", text)
	}

	connect := func() *statusFramePage {
		t.Helper()
		again := dialStatusFramePage(t, page.serverURL, room, writableStatusFramePage())
		again.doc = page.doc
		again.answerToken()
		return again
	}
	reconnect := func() *statusFramePage {
		t.Helper()
		again := connect()
		again.handshake()
		return again
	}
	requireUnconfirmed(reconnect(), 2)

	live.SetApplyBudget(splitBudget)
	if status := reconnect().statuses[0]; status != 1 {
		t.Fatalf("the deletion that comes again within the bound was answered %d, want 1", status)
	}
	requireRoomHolds(t, s, room, page)
	if text := markdownIn(live); strings.Count(text, "one three") != 3 {
		t.Fatalf("the document still has a deleted word: %q", text)
	}

	live.SetApplyBudget(tight)
	client := page.doc.ClientID()
	from := page.doc.StateVector()[client]
	docspeer.Transact(page.doc, deleteInEach(1, 1))
	docspeer.Transact(page.doc, appendParagraphs(page.doc, "Typed offline."))
	offline := connect()
	offline.readUntil("the close after the deletion and the text in one message", func() bool { return offline.ended != nil })
	requireSizeClose(t, offline, "the deletion and the text typed offline", contracts.DocumentUpdateRefusedCloseReason, [][2]uint64{{uint64(client), from}})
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

func pastTheBound(t *testing.T, s *Service, room string, other *statusFramePage, client crdt.ClientID) (*crdt.Doc, []byte) {
	t.Helper()
	requireSaved(t, other, "the document", docspeer.Transact(other.doc, appendParagraphs(other.doc, slices.Repeat([]string{"one two three"}, 3)...)))
	waitForLandedAppends(t, s, room)
	s.srv.GetDoc(room).SetApplyBudget(func(any) crdt.ApplyBudget { return crdt.ApplyBudget{Decoded: -1, Structs: -1, Bytes: -1, Split: 2} })
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(other.doc, nil), client)
	blocks := writer.GetXmlFragment(fragmentName).Children()[1:4]
	return writer, docspeer.Transact(writer, func(txn *crdt.Transaction) {
		for _, block := range blocks {
			text := block.(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
			text.Delete(txn, 4, 3)
			text.Insert(txn, 4, "2", nil)
		}
	})
}

func TestAnEditPastTheBoundTakesOutAWaitingEditOnlyWhereItRepeatsAllOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		repeated int
	}{{"a part of it", 1}, {"all of it", 2}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, room, page, other, _ := pageCheckRoom(t, "Seed.")
			_, edit := pastTheBound(t, s, room, other, 1300)
			var earlier, waiting [][]byte
			pairs := [][2]uint64{{1300, 0}}
			for _, client := range []crdt.ClientID{1301, 1302} {
				writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(other.doc, nil), client)
				earlier = append(earlier, docspeer.Transact(writer, appendParagraphs(writer, "Earlier.")))
				if row.repeated == 2 {
					pairs = append(pairs, [2]uint64{uint64(client), writer.StateVector()[client]})
				}
				waiting = append(waiting, docspeer.Transact(writer, appendParagraphs(writer, "It waited.")))
			}
			requireWaits(t, other, "an edit whose earlier part is missing", mergedEdits(t, waiting...))
			waitForLandedAppends(t, s, room)

			page.sendSync(ygsync.EncodeUpdate(mergedEdits(t, append([][]byte{edit}, waiting[:row.repeated]...)...)))
			page.readUntil("the close after the edit past the bound", func() bool { return page.ended != nil })
			requireSizeClose(t, page, "the edit past the bound", contracts.DocumentUpdateRefusedCloseReason, pairs)
			refused := make(map[crdt.ClientID]uint64)
			for _, pair := range pairs {
				refused[crdt.ClientID(pair[0])] = pair[1]
			}
			requireRefusedClients(t, s.store, room, refused)

			requireSaved(t, other, "the earlier part", mergedEdits(t, earlier...))
			landed := 2
			if row.repeated == 2 {
				landed = 0
			}
			if text := markdownIn(s.srv.GetDoc(room)); strings.Count(text, "It waited.") != landed || strings.Count(text, "Earlier.") != 2 {
				t.Fatalf("the document has %d parts of the edit that waited, want %d: %q", strings.Count(text, "It waited."), landed, text)
			}
		})
	}
}

func TestARefusalLeavesAWaitingEditThatItsRoomHasNotRead(t *testing.T) {
	t.Parallel()
	s, room, _, other, _ := pageCheckRoom(t, "Seed.")
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(other.doc, nil), 1304)
	docspeer.Transact(writer, appendParagraphs(writer, "Earlier."))
	fragment, typed := writer.GetXmlFragment(fragmentName), appendParagraphs(writer, "It waited.")
	waiting := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		typed(tx)
		fragment.Delete(tx, fragment.Len()-2, 1)
	})
	requireWaits(t, other, "an edit whose earlier part is missing", waiting)
	waitForLandedAppends(t, s, room)
	whole := mustInsertedRanges(t, waiting)
	deletes, err := deletedRanges(waiting)
	if err != nil || len(deletes) == 0 {
		t.Fatalf("the edit deletes %v (%v), want its earlier part", deletes, err)
	}
	part := whole[0]
	part.length--
	decision := refusalDecision{items: firstClocks(whole), cause: crdt.ErrApplyBudget, alone: true}
	for name, repeats := range map[string]repeatedEdit{
		"a part of its text":      {ranges: []guardedRange{part}, deletes: deletes},
		"none of what it deletes": {ranges: whole},
	} {
		decision.repeats = &repeats
		if _, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision); !errors.Is(err, ErrRoomBehindHead) {
			t.Fatalf("the refusal of a message that repeats %s of the waiting edit: %v, want the room behind its history", name, err)
		}
		requireRefusedClients(t, s.store, room, nil)
		if items := itemsBesideWaiting(repeats, nil, []repeatedEdit{{ranges: whole, deletes: deletes}}); len(items) != 0 {
			t.Fatalf("the refusal of a message that repeats %s of the waiting edit takes out %v of it", name, items)
		}
	}
	decision.repeats = &repeatedEdit{ranges: whole, deletes: deletes}
	if _, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, decision); err != nil {
		t.Fatalf("the refusal of a message that repeats all of the waiting edit: %v", err)
	}
	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{1304: whole[0].clock})
}

func TestARefusalThatFollowsFromOneTheDocumentDoesNotHoldIsNotStored(t *testing.T) {
	t.Parallel()
	s, room, _, _, _ := pageCheckRoom(t, "Seed.")
	refuse := func(client crdt.ClientID, cause error) error {
		_, err := s.persistence.pgVersioned().refuseDecided(context.Background(), room, refusalDecision{items: []crdt.ID{{Client: client}}, cause: cause})
		return err
	}
	follows := &refusedSuffixError{pairs: [][2]uint64{{1310, 0}}}
	if err := refuse(1311, follows); !errors.Is(err, ErrRoomBehindHead) {
		t.Fatalf("the refusal that follows from none: %v, want the room behind its history", err)
	}
	requireRefusedClients(t, s.store, room, nil)
	for _, err := range []error{refuse(1310, crdt.ErrApplyBudget), refuse(1311, follows)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	requireRefusedClients(t, s.store, room, map[crdt.ClientID]uint64{1310: 0, 1311: 0})
}

func TestAWaitingEditIsNotRefusedForTextThatTheDocumentDoesNotStore(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, textOfBytes("", 1_047_000), nil)
	page := r.dial(t, currentPageCapabilities)
	leaving, revoked := dialLeavingPage(t, r.service, r.room)
	ended := make(chan error, 1)
	r.service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { ended <- err }
	writer := r.writer(t, 1312)
	before := docspeer.Transact(writer, typeParagraph(writer, "before"))
	requireWaits(t, page, "4,096 characters", insertedText(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 1313), strings.Repeat("z", 4096), nil))
	waitForLandedAppends(t, r.service, r.room)
	revoked.Store(true)
	leaving.sendSync(ygsync.EncodeUpdate(before))
	if err := testwait.Receive(t, "the end of the waiting edit's refusal", ended); err == nil {
		t.Error("the waiting edit was refused for a text whose last edit the document did not store")
	}
	requireRefusedClients(t, r.service.store, r.room, nil)
}

func TestAnEditPastTheBoundBeforeAWaitingEditIsNotRefused(t *testing.T) {
	t.Parallel()
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	writer, edit := pastTheBound(t, s, room, other, 1303)
	requireWaits(t, other, "an edit whose earlier part is missing", docspeer.Transact(writer, appendParagraphs(writer, "It waited.")))
	waitForLandedAppends(t, s, room)
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(edit))
	page.readUntil("the answer to the edit past the bound", func() bool { return len(page.statuses) > answered })
	if status := page.statuses[answered]; status != 0 || page.ended != nil {
		t.Fatalf("the edit was answered %d with the end %v, want 0 and no end", status, page.ended)
	}
	requireRefusedClients(t, s.store, room, nil)
	s.srv.GetDoc(room).SetApplyBudget(splitBudget)
	requireSaved(t, page, "the same edit within the bound", edit)
	if text := markdownIn(s.srv.GetDoc(room)); !strings.Contains(text, "It waited.") || strings.Count(text, "one 2 three") != 3 {
		t.Fatalf("the document lacks the edit that waited or the one before it: %q", text)
	}
}

func dialLeavingPage(t *testing.T, s *Service, room string) (*statusFramePage, *atomic.Bool) {
	t.Helper()
	revoked := new(atomic.Bool)
	check := func(context.Context, store.Queryer, string) (bool, error) { return !revoked.Load(), nil }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r.WithContext(WithDecidedSocketCaller(r.Context(), PersonCaller("mallory"), check)))
	}))
	testcleanup.Add(t, server.Close)
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	return page, revoked
}

func TestAPageWithoutItsProjectStoresNoRefusal(t *testing.T) {
	t.Parallel()
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	leaving, revoked := dialLeavingPage(t, s, room)
	_, edit := pastTheBound(t, s, room, other, other.doc.ClientID())
	revoked.Store(true)
	leaving.sendSync(ygsync.EncodeUpdate(edit))
	leaving.readUntil("the end of the page without its project", func() bool { return leaving.ended != nil })
	requireRefusedClients(t, s.store, room, nil)
	waitForNoLiveDocument(t, s, room)

	again := dialWritableStatusFramePage(t, page.serverURL, room)
	again.doc = other.doc
	again.handshake()
	requireSaved(t, again, "the next edit of the other page", docspeer.Transact(other.doc, appendParagraphs(other.doc, "Still saved.")))
	if text := markdownIn(s.srv.GetDoc(room)); !strings.Contains(text, "Still saved.") {
		t.Fatalf("the document lacks the other page's next edit: %q", text)
	}
}

func TestAPageWithoutItsProjectStoresNoRefusalOfAMessageThatItBegan(t *testing.T) {
	t.Parallel()
	full, other := openFullRoom(t, 600_000, 600_000)
	leaving, revoked := dialLeavingPage(t, full.service, full.room)
	full.saveStart(t, leaving)
	revoked.Store(true)
	other.sendSync(ygsync.EncodeUpdate(full.waiting))
	leaving.readUntil("the end of the page without its project", func() bool { return leaving.ended != nil })
	requireRefusedClients(t, full.service.store, full.room, nil)
	waitForNoLiveDocument(t, full.service, full.room)
}

func TestARefusalThatFollowsFromAnUnstoredOneIsNotStored(t *testing.T) {
	t.Parallel()
	s, room, page, other, _ := pageCheckRoom(t, "Seed.")
	leaving, revoked := dialLeavingPage(t, s, room)
	_, edit := pastTheBound(t, s, room, other, 1307)
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(other.doc, nil), 1308)
	earlier := docspeer.Transact(writer, appendParagraphs(writer, "Earlier."))
	waiting := docspeer.Transact(writer, appendParagraphs(writer, "It waited."))
	requireWaits(t, other, "an edit whose earlier part is missing", waiting)
	waitForLandedAppends(t, s, room)

	var held atomic.Bool
	storing, release, ended := make(chan struct{}), make(chan struct{}), make(chan error, 2)
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	s.beforeGuardedRefusal = func(string, []crdt.ID) {
		if held.CompareAndSwap(false, true) {
			close(storing)
			<-release
		}
	}
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { ended <- err }
	instance := s.liveInstance(room)
	leaving.sendSync(ygsync.EncodeUpdate(mergedEdits(t, edit, waiting)))
	testwait.Receive(t, "the store of the first refusal", storing)
	page.sendSync(ygsync.EncodeUpdate(earlier))
	testwait.Until(t, "the refusal of the edit that waited", func() (int, bool) {
		instance.refusingMu.Lock()
		defer instance.refusingMu.Unlock()
		return len(instance.refusing), len(instance.refusing) == 2
	})
	revoked.Store(true)
	let()
	for range 2 {
		if err := testwait.Receive(t, "the end of a refusal", ended); err == nil {
			t.Error("a refusal of a page without its project was stored, or one that follows from it")
		}
	}
	requireRefusedClients(t, s.store, room, nil)
}

func TestEachOfManyWaitingEditsIsDecidedOnce(t *testing.T) {
	t.Parallel()
	const waiting = 100_000
	t.Run("each is saved because of the one before it", func(t *testing.T) {
		t.Parallel()
		var repeats repeatedEdit
		edits := make([]repeatedEdit, waiting)
		for index := range edits {
			own, next := crdt.ClientID(index), crdt.ClientID(index+1)
			edits[index].ranges = []guardedRange{{client: own, clock: 5, length: 1}, {client: next, clock: 10, length: 1}}
			repeats.ranges = append(repeats.ranges, guardedRange{client: next, length: 20})
		}
		decided := make(chan []crdt.ID, 1)
		go func() { decided <- itemsBesideWaiting(repeats, nil, edits) }()
		items := testwait.Receive(t, "what is refused beside the waiting edits", decided)
		if len(items) != waiting || slices.ContainsFunc(items, func(item crdt.ID) bool { return item.Clock != 11 }) {
			t.Fatalf("%d parts are refused, want %d, each after the waiting edit that its client has", len(items), waiting)
		}
	})
	t.Run("each falls with the one after it", func(t *testing.T) {
		t.Parallel()
		edits := make([][]guardedRange, waiting)
		for index := range edits {
			edits[index] = []guardedRange{{client: crdt.ClientID(index + 1), clock: 10, length: 1}, {client: crdt.ClientID(index), clock: 5, length: 1}}
		}
		from := map[crdt.ClientID]uint64{waiting: 0}
		decided := make(chan int, 1)
		go func() { decided <- len(fallenWith(from, edits, func(int) bool { return false })) }()
		if fallen := testwait.Receive(t, "the edits that fall", decided); fallen != waiting || len(from) != waiting+1 {
			t.Fatalf("%d edits of %d clients fell, want %d of %d", fallen, len(from), waiting, waiting+1)
		}
	})
	t.Run("each stands beside two messages that repeat it", func(t *testing.T) {
		t.Parallel()
		judge := &roomRendering{}
		part := func(index int, length uint64) []guardedRange {
			return []guardedRange{{client: crdt.ClientID(index), clock: 5, length: length}}
		}
		for index := range waiting {
			judge.messages.waiting = append(judge.messages.waiting, &waitingMessage{ranges: part(index, 10), record: new(messageRecord)})
		}
		decided := make(chan int, 1)
		go func() {
			for _, clock := range []uint64{9, 8} {
				decision := refusalDecision{alone: true}
				for index := range waiting {
					decision.items = append(decision.items, crdt.ID{Client: crdt.ClientID(index), Clock: clock})
				}
				fallen := judge.refusedBy(decision.items, nil)
				decision.noteWaiting(judge.messages.waiting, fallen)
				judge.dropRefused(decision.items)
			}
			stand := 0
			for index, message := range judge.messages.waiting {
				if slices.Equal(message.ranges, part(index, 3)) &&
					!message.record.refusedWhole(map[crdt.ClientID]uint64{crdt.ClientID(index): 8}, part(index, 10)) {
					stand++
				}
			}
			decided <- stand
		}()
		if stand := testwait.Receive(t, "what is left of the waiting edits", decided); stand != waiting {
			t.Fatalf("%d waiting edits stand with what lies before both refusals, want %d", stand, waiting)
		}
	})
	for version, name := range []string{"one edit of many parts is refused before it is stored", "one edit of many parts is refused after it is stored"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ranges []guardedRange
			for index := range waiting / 2 {
				ranges = append(ranges, guardedRange{client: crdt.ClientID(index + 1), clock: 3, length: 1}, guardedRange{clock: uint64(2*index + 1), length: 1})
			}
			message := &waitingMessage{ranges: ranges, record: new(messageRecord)}
			message.record.version.Store(int64(version))
			var rows []waitingMessage
			if version != 0 {
				rows = []waitingMessage{{version: int64(version), ranges: ranges}}
			}
			decided := make(chan map[crdt.ClientID]uint64, 1)
			go func() {
				decision := refusalDecision{items: firstClocks(ranges)}
				decision.noteWaiting([]*waitingMessage{message}, nil)
				from, _ := decision.refused(rows, crdt.StateVector{0: 2})
				decided <- from
			}()
			from := testwait.Receive(t, "the clocks that are refused", decided)
			if first := uint64(3 - 2*version); len(from) != waiting/2+1 || from[1] != 3 || from[0] != first {
				t.Fatalf("%d clients are refused, one from %d and one from %d, want %d, from 3 and from %d", len(from), from[1], from[0], waiting/2+1, first)
			}
		})
	}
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
