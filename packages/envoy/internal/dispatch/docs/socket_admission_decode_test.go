package docs

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedDecodes is each decode of one room's stored state, in order, with the state it decoded:
// those a socket's admission made (Service.treeDecoding) and those the room's load hook made
// (Service.bootstrapping).
type storedDecodes struct {
	mu        sync.Mutex
	admission [][]byte
	room      [][]byte
}

// countStoredDecodes records on service each decode of room's stored state from here on.
func countStoredDecodes(service *Service, room string) *storedDecodes {
	decodes := &storedDecodes{}
	service.treeDecoding = func(name string, state []byte) {
		if name == room {
			decodes.mu.Lock()
			defer decodes.mu.Unlock()
			decodes.admission = append(decodes.admission, state)
		}
	}
	service.bootstrapping = func(name string, state []byte) {
		if name == room {
			decodes.mu.Lock()
			defer decodes.mu.Unlock()
			decodes.room = append(decodes.room, state)
		}
	}
	return decodes
}

func (d *storedDecodes) taken() (admission, room [][]byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.admission), slices.Clone(d.room)
}

// offeredPreload is what the cold sockets of one room offered its load (offerPreload), read as
// each offer stood when it was made (Service.afterSocketPreload): the number of offers, and of
// the last one stored, the preload and a weak pointer to the document it held. A single socket's
// offer is read there before any load can take it: its room loads only once its admission has
// returned.
type offeredPreload struct {
	mu      sync.Mutex
	offers  int
	preload *preloadedDocument
	heldDoc bool
	doc     weak.Pointer[crdt.Doc]
}

// watchOffers records on service each offer a cold socket of room makes from here on.
func watchOffers(service *Service, room string) *offeredPreload {
	offered := &offeredPreload{}
	service.afterSocketPreload = func(name string, _ *persistence.LoadResult) {
		if name != room {
			return
		}
		offered.mu.Lock()
		defer offered.mu.Unlock()
		offered.offers++
		value, stored := service.preloads.Load(room)
		if !stored {
			return
		}
		preload := value.(*preloadedDocument)
		offered.preload, offered.heldDoc = preload, preload.doc != nil
		if preload.doc != nil {
			offered.doc = weak.Make(preload.doc)
		}
	}
	return offered
}

func (o *offeredPreload) taken() (offers int, preload *preloadedDocument, heldDoc bool, doc *crdt.Doc) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.offers, o.preload, o.heldDoc, o.doc.Value()
}

// requireOfferEmptied fails t unless the preload that carried room's document to its load holds
// nothing of it any more, now that the room has loaded: not the history, nor the admission's tree
// and rendering, nor the document, which the room alone reaches from here; and unless the load's
// record holds no state for the load hook to decode, only the history's size. The preload is read
// after a hold on the room's record, which the load takes after it emptied the preload.
func requireOfferEmptied(t *testing.T, service *Service, room string, preload *preloadedDocument, historyBytes int) {
	t.Helper()
	if state := service.lockExistingState(room); state != nil {
		service.unlockState(room, state)
	}
	if preload.doc != nil || preload.loaded.Update != nil || preload.rendered.tree != nil || preload.rendered.rendering != nil {
		t.Errorf("the taken preload still holds the document %t, the history %t, the tree %t and the rendering %t, want none of them",
			preload.doc != nil, preload.loaded.Update != nil, preload.rendered.tree != nil, preload.rendered.rendering != nil)
	}
	if _, kept := service.preloads.Load(room); kept {
		t.Error("a preload of the room is still stored after its load")
	}
	value, recorded := service.roomLoads.Load(room)
	if !recorded {
		t.Fatal("the room's load left no record")
	}
	load := value.(*roomLoad)
	load.mu.Lock()
	state, size := load.state, load.size
	load.mu.Unlock()
	if state != nil || size != historyBytes {
		t.Errorf("the load's record holds %d bytes of state and a history of %d bytes, want no state and the %d-byte history", len(state), size, historyBytes)
	}
}

// browserFormattingCleanups applies to room, as a browser peer's updates reach it, a paragraph of
// emphasis written and partly overwritten (writeItalicLeavingMarkers), and answers the local
// transactions the room ran meanwhile: ygo's format cleanup runs one after each remote apply that
// touches formatted text, and none in a document that has it off.
func browserFormattingCleanups(t *testing.T, service *Service, room string) int {
	t.Helper()
	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, encodedRoom(t, service, room), nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	fragment := browser.GetXmlFragment(fragmentName)
	var text *crdt.YXmlText
	cleanups := 0
	commit := func(change func(*crdt.Transaction)) {
		t.Helper()
		before := browser.StateVector()
		browser.Transact(change)
		update := crdt.EncodeStateAsUpdateV1(browser, before)
		origin := &browserOrigin{}
		err := service.srv.Apply(context.Background(), room, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
			unsubscribe := doc.OnAfterTransaction(func(txn *crdt.Transaction) {
				if txn.Local {
					cleanups++
				}
			})
			defer unsubscribe()
			if err := crdt.ApplyUpdateV1(doc, update, origin); err != nil {
				t.Errorf("apply the browser's update: %v", err)
			}
		})
		if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
			t.Fatalf("send the browser's update: %v", err)
		}
	}
	commit(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, fragment.Len(), paragraph)
		text = crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
	})
	writeItalicLeavingMarkers(func(change func(*crdt.YXmlText, *crdt.Transaction)) {
		commit(func(txn *crdt.Transaction) { change(text, txn) })
	})
	return cleanups
}

// A cold socket's open decodes the document's stored state once. Its admission decodes it to read
// the tree it judges (loadDecodedTree), and the room's load takes that very document as the room's
// own (LoadDocument) rather than decoding the state again in its load hook (bootstrapLoadedState).
// The preload that carried the document holds nothing of it once the room has loaded. The room
// serves the document as one it decoded itself: it reads the stored text, cleans up formatting
// after a browser's update as a room whose load turned the cleanup back on does, and takes a write.
func TestAColdSocketOpenDecodesTheStoredStateOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	decodes := countStoredDecodes(service, artifactID)
	offered := watchOffers(service, artifactID)

	admitSocket(t, server.URL, artifactID, "a cold open")

	admission, room := decodes.taken()
	if len(admission) != 1 || len(room) != 0 {
		t.Fatalf("a cold socket's open decoded the stored state %d times in its admission and %d times in the room's load, want once in all, in its admission", len(admission), len(room))
	}
	offers, preload, heldDoc, handed := offered.taken()
	if offers != 1 || preload == nil || !heldDoc {
		t.Fatalf("the cold socket made %d offers, stored %t, holding a document %t; want one stored offer holding the document its admission decoded", offers, preload != nil, heldDoc)
	}
	if live := service.srv.GetDoc(artifactID); live == nil || live != handed {
		t.Fatalf("the room's document is %p, want the document the admission decoded (%p)", live, handed)
	}
	requireOfferEmptied(t, service, artifactID, preload, len(admission[0]))

	ctx := context.Background()
	if text, err := service.Text(ctx, artifactID); err != nil || !strings.Contains(text, "Room cap probe.") {
		t.Fatalf("the room reads %q (%v), want the stored text", text, err)
	}
	if cleanups := browserFormattingCleanups(t, service, artifactID); cleanups == 0 {
		t.Fatal("the room ran no format cleanup after a browser's formatting: the document it was handed kept the cleanup off")
	}
	if _, err := joinedReplaceText(service, artifactID, "Written after a cold open.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write to the room: %v", err)
	}
	if text, err := service.Text(ctx, artifactID); err != nil || !strings.Contains(text, "Written after a cold open.") {
		t.Fatalf("after a write the room reads %q (%v), want the write's text", text, err)
	}
	if admission, room := decodes.taken(); len(admission) != 1 || len(room) != 0 {
		t.Fatalf("the room's use decoded the stored state %d times in admissions and %d in loads, want none past the open's one", len(admission)-1, len(room))
	}
}

// Where a cold socket's admission hands its room's load no document, the load answers as it does
// for a state it reads as bytes, and the room decodes the stored state itself. A preload the head
// has moved past is not taken, so the room decodes the store's state, with the update appended
// after the admission read the history. A state holding a guarded landing, whose judged scratch
// part the admission's document holds, is offered without that document, so the room decodes the
// state the admission read and restores the guarded part itself once it is ready (onRoomReady).
func TestAColdLoadThatTakesNoDocumentDecodesTheStoredStateItself(t *testing.T) {
	t.Parallel()
	t.Run("a preload behind the head", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		artifactID := createDocuments(t, database, 1)[0]
		decodes := countStoredDecodes(service, artifactID)
		offered := watchOffers(service, artifactID)
		moved, err := encodeDocumentTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
			Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "appended"}},
		}}})
		if err != nil {
			t.Fatalf("encode the update to append: %v", err)
		}
		var appended atomic.Bool
		service.afterSocketAdmitted = func(room string) {
			if room == artifactID && !appended.Swap(true) {
				if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, moved); err != nil {
					t.Errorf("append an update after the admission read the history: %v", err)
				}
			}
		}

		admitSocket(t, server.URL, artifactID, "a cold open whose history moves after its admission")

		admission, room := decodes.taken()
		if len(admission) != 1 || len(room) != 1 {
			t.Fatalf("the open decoded the stored state %d times in its admission and %d times in the room's load, want once in each", len(admission), len(room))
		}
		if bytes.Equal(room[0], admission[0]) {
			t.Fatal("the room decoded the state the admission read, which the head has moved past")
		}
		offers, preload, heldDoc, handed := offered.taken()
		if offers != 1 || preload == nil || !heldDoc {
			t.Fatalf("the cold socket made %d offers, stored %t, holding a document %t; want one stored offer holding a document, so nothing here is tested", offers, preload != nil, heldDoc)
		}
		if live := service.srv.GetDoc(artifactID); live == nil || live == handed {
			t.Fatalf("the room's document is %p, want one of the room's own, not the stale document the admission decoded", live)
		}
		if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "appended") {
			t.Fatalf("the room reads %q (%v), want the update appended after the admission", text, err)
		}
	})
	t.Run("a guarded landing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		_, artifactID, _ := storeGuardedHistoryIn(t, database, false, false)
		service, server := newTestServiceInstance(t, database)
		decodes := countStoredDecodes(service, artifactID)
		offered := watchOffers(service, artifactID)

		admitSocket(t, server.URL, artifactID, "a cold open of a history holding a guarded landing")

		admission, room := decodes.taken()
		if len(admission) != 1 || len(room) != 1 {
			t.Fatalf("the open decoded the stored state %d times in its admission and %d times in the room's load, want once in each", len(admission), len(room))
		}
		if len(room[0]) == 0 || &room[0][0] != &admission[0][0] {
			t.Fatal("the room decoded a state other than the one the admission read and offered")
		}
		offers, preload, heldDoc, _ := offered.taken()
		if offers != 1 || preload == nil || heldDoc {
			t.Fatalf("the cold socket made %d offers, stored %t, holding a document %t; want one stored offer holding none", offers, preload != nil, heldDoc)
		}
		live := service.srv.GetDoc(artifactID)
		if live == nil || live.PendingStats().Guarded == 0 {
			t.Fatal("the room holds no guarded part: it did not restore the one its history holds")
		}
	})
}

// An admission that refuses its socket offers the room's load nothing, so no load takes the
// document it decoded. A cold document only the renderer refuses is decoded once, by the refused
// admission, which stores no preload and loads no room; the room a later load makes decodes the
// stored state itself.
func TestARefusedAdmissionHandsTheRoomNoDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	// The refused socket's close takes the service's close-frame span (closeRefusedSocket), which
	// ends at the shared give-up rather than production's one second of the wall clock.
	service.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
	seedServiceText(t, service, artifactID, "before")
	closeDocumentRoom(t, service, artifactID)
	ctx := context.Background()
	if err := AppendRenderOnlySchemaViolationForTest(ctx, service.store, artifactID); err != nil {
		t.Fatal(err)
	}
	decodes := countStoredDecodes(service, artifactID)
	offered := watchOffers(service, artifactID)
	server := newTestServer(t, service)

	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document only the renderer refuses: response=%v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(socketDeadline(t))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
		t.Fatalf("the socket's first frame = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
	}

	admission, room := decodes.taken()
	if len(admission) != 1 || len(room) != 0 {
		t.Fatalf("the refused open decoded the stored state %d times in its admission and %d times in a room's load, want once, in its admission", len(admission), len(room))
	}
	if offers, _, _, _ := offered.taken(); offers != 0 {
		t.Fatalf("the refused admission made %d offers to the room's load, want none", offers)
	}
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Fatal("the refused admission stored a preload")
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the refused socket loaded a room")
	}

	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if _, room := decodes.taken(); len(room) != 1 || !bytes.Equal(room[0], admission[0]) {
		t.Fatalf("the later load decoded %d states, want the stored state decoded once, in the room's load", len(room))
	}
}
