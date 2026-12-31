package docs

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestACopyHoldsEveryItemOneClientWroteAheadOfItsParent(t *testing.T) {
	t.Parallel()
	const blocks = 150_000
	live := crdt.New(crdt.WithClientID(1_000_000))
	fragment := live.GetXmlFragment(fragmentName)
	live.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
	})
	browser := crdt.New(crdt.WithClientID(5))
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	paragraph := browser.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement)
	browser.Transact(func(txn *crdt.Transaction) {
		for range blocks {
			paragraph.InsertElement(txn, 0, crdt.NewYXmlElement("hard_break"))
		}
	})
	if err := crdt.ApplyUpdateV1(live, crdt.EncodeStateAsUpdateV1(browser, live.StateVector()), nil); err != nil {
		t.Fatalf("apply the browser's blocks to the room: %v", err)
	}
	state := crdt.EncodeStateAsUpdateV1(live, nil)

	decoded := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(decoded, state, nil); err != nil {
		t.Fatalf("decode the room's state: %v", err)
	}
	if !bytes.Equal(crdt.EncodeStateAsUpdateV1(decoded, nil), state) {
		t.Fatal("the decoded copy holds a different document from its room")
	}
	fork, err := buildFork(42, state)
	if err != nil {
		t.Fatalf("fork the room for a write: %v", err)
	}
	if !bytes.Equal(crdt.EncodeStateAsUpdateV1(fork, nil), state) {
		t.Fatal("the fork holds a different document from its room")
	}
}

const storedHistoryBlocks = 150_000

func TestAStoredHistoryLoadsEveryItemOneClientWroteAheadOfItsParent(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	persist := NewPgVersioned(service.store)
	live := crdt.New(crdt.WithClientID(1_000_000))
	liveFragment := live.GetXmlFragment(fragmentName)
	live.Transact(func(txn *crdt.Transaction) {
		liveFragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
	})
	if _, err := persist.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(live, nil)); err != nil {
		t.Fatalf("store the server's paragraph: %v", err)
	}
	browser := crdt.New(crdt.WithClientID(5))
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	browserFragment := browser.GetXmlFragment(fragmentName)
	for range 2 {
		before := browser.StateVector()
		browser.Transact(func(txn *crdt.Transaction) {
			for range storedHistoryBlocks / 2 {
				browserFragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
			}
		})
		if _, err := persist.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(browser, before)); err != nil {
			t.Fatalf("store the browser's paragraphs: %v", err)
		}
	}
	want, err := renderDocument(browser)
	if err != nil {
		t.Fatalf("render the browser's document: %v", err)
	}

	t.Run("reads with no room resident", func(t *testing.T) {
		if service.srv.GetDoc(artifactID) != nil {
			t.Fatal("the document's room is resident before the read")
		}
		if text, err := service.Text(ctx, artifactID); err != nil || text != want {
			t.Fatalf("read the stored history: %d bytes (%v), want the browser's %d", len(text), err, len(want))
		}
	})
	t.Run("opens in a room", func(t *testing.T) {
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("open a room on the stored history: %v", err)
		}
		room := service.srv.GetDoc(artifactID)
		if room == nil {
			t.Fatal("no room is resident after it opened")
		}
		tree, err := service.liveTree(room)
		if err != nil {
			t.Fatalf("read the room's live tree: %v", err)
		}
		if text, err := renderTree(tree); err != nil || text != want {
			t.Fatalf("the room renders %d bytes (%v), want the browser's %d", len(text), err, len(want))
		}
		if err := service.Evict(ctx, artifactID); err != nil {
			t.Fatalf("evict the room: %v", err)
		}
	})
	t.Run("refuses a rebuild with its history intact", func(t *testing.T) {
		before, err := persist.Load(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the history before the rebuild: %v", err)
		}
		if _, _, err := rebuildDocument(t, service, artifactID, nil); !errors.Is(err, ErrDocumentLoads) {
			t.Fatalf("rebuild a document whose history loads: %v, want ErrDocumentLoads", err)
		}
		after, err := persist.Load(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the history after the refused rebuild: %v", err)
		}
		if after.Version != before.Version || !bytes.Equal(after.Update, before.Update) {
			t.Fatalf("the refused rebuild moved the history from version %d (%d bytes) to version %d (%d bytes)", before.Version, len(before.Update), after.Version, len(after.Update))
		}
	})
}

const browserUpdateBlocks = 75_000

func TestTheStoreTakesOneBrowserUpdateItsRoomTook(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "before")
	persist := NewPgVersioned(service.store)
	seeded, err := persist.Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the seeded document: %v", err)
	}
	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, seeded.Update, nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	fragment := browser.GetXmlFragment(fragmentName)
	before := browser.StateVector()
	browser.Transact(func(txn *crdt.Transaction) {
		for block := range browserUpdateBlocks {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, 0, paragraph)
			paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, "browser-"+strconv.Itoa(block))
		}
	})
	update := crdt.EncodeStateAsUpdateV1(browser, before)
	if err := crdt.ApplyUpdateV1(crdt.New(), update, nil); err == nil {
		t.Fatal("ygo's default pending queue took the browser's update; this test no longer reaches the queue")
	}
	want, err := renderDocument(browser)
	if err != nil {
		t.Fatalf("render the browser's document: %v", err)
	}

	t.Run("a room stores it and keeps it", func(t *testing.T) {
		httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, httpServer.Close)
		peer := connectWriter(t, httpServer.URL, artifactID, "alice")
		waitFor(t, 10*time.Second, "the peer's room to open", func() bool {
			return service.srv.GetDoc(artifactID) != nil
		})
		state := service.room(artifactID)
		head, err := persist.Head(ctx, artifactID)
		if err != nil {
			t.Fatalf("read the document's head: %v", err)
		}
		if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("send the browser's update: %v", err)
		}
		stored := func() bool {
			versions, err := persist.ListVersions(ctx, artifactID)
			if err != nil {
				return false
			}
			for _, version := range versions {
				if version.Version <= head {
					return false
				}
				got, _, ok, err := persist.GetUpdate(ctx, artifactID, version.Version)
				if items, counted := updateItems(got); err == nil && ok && counted && items == 2*browserUpdateBlocks {
					return true
				}
			}
			return false
		}
		waitFor(t, time.Minute, "the room to store the browser's update or fail", func() bool {
			return state.failure() != nil || stored()
		})
		if err := state.failure(); err != nil {
			t.Fatalf("the browser's update failed the room: %v", err)
		}
		if text, err := service.Text(ctx, artifactID); err != nil || text != want {
			t.Fatalf("the room renders %d bytes (%v), want the browser's %d", len(text), err, len(want))
		}
		if err := service.Evict(ctx, artifactID); err != nil {
			t.Fatalf("evict the room: %v", err)
		}
		if text, err := service.Text(ctx, artifactID); err != nil || text != want {
			t.Fatalf("the stored history renders %d bytes (%v), want the browser's %d", len(text), err, len(want))
		}
	})
	t.Run("a transaction appends it", func(t *testing.T) {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := persist.AppendUpdateTx(ctx, tx, artifactID, update, true); err != nil {
			t.Fatalf("append the browser's update in a transaction: %v", err)
		}
	})
}

func TestAReadPointAndForkHoldWhatACommitParked(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open a room on the seeded document: %v", err)
	}
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	if service.renderingOf(room) == nil {
		t.Fatal("the room keeps no rendering state")
	}

	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("open the document in the browser: %v", err)
	}
	synced := browser.StateVector()
	peerAppend(t, browser, "Second.\n")
	filler := crdt.EncodeStateAsUpdateV1(browser, synced)
	gap := browser.StateVector()
	peerAppend(t, browser, "Third.\n")
	parking := crdt.EncodeStateAsUpdateV1(browser, gap)
	want, err := renderDocument(browser)
	if err != nil {
		t.Fatalf("render the browser's document: %v", err)
	}

	integrated := crdt.EncodeStateAsUpdateV1(room, nil)
	if err := crdt.ApplyUpdateV1(room, parking, "peer"); err != nil {
		t.Fatalf("apply the browser's second edit to the room: %v", err)
	}
	if parked := room.PendingStats(); parked.Items == 0 {
		t.Fatal("the room integrated the browser's second edit whole; without the first it must park it")
	}
	parkedState, _, _, err := service.readPoint(artifactID, room)
	if err != nil {
		t.Fatalf("readPoint while the edit is parked: %v", err)
	}
	if got := renderedWith(t, parkedState, filler); got != want {
		t.Errorf("a read point taken while the edit was parked, caught up, renders %q, want %q", got, want)
	}
	parkedWrite := openReadPoint(t, service, artifactID, room, crdt.NewClientID())
	parkedRead := readInSpeculation(t, service, parkedWrite, room)
	if len(parkedWrite.parked) == 0 {
		t.Fatal("the write's read point holds nothing of what the browser's second edit parked")
	}
	if got, want := parkedRead.vector, room.StateVector(); !maps.Equal(got, want) {
		t.Errorf("the write's read while the edit was parked stands at %v, want the room's %v", got, want)
	}
	pointState := newDocumentCopy()
	for _, update := range [][]byte{integrated, parkedWrite.parked} {
		if err := crdt.ApplyUpdateV1(pointState, update, nil); err != nil {
			t.Fatalf("apply the room's integrated state and the write's parked work: %v", err)
		}
	}
	if got := renderedWith(t, crdt.EncodeStateAsUpdateV1(pointState, nil), filler); got != want {
		t.Errorf("a write's read point taken while the edit was parked, with the work it holds parked, caught up, renders %q, want %q", got, want)
	}
	if got := renderedWith(t, crdt.EncodeStateAsUpdateV1(room, nil), filler); got != want {
		t.Errorf("a copy of the room taken while the edit was parked, caught up, renders %q, want %q", got, want)
	}

	if err := crdt.ApplyUpdateV1(room, filler, "peer"); err != nil {
		t.Fatalf("apply the browser's first edit to the room: %v", err)
	}
	if got, err := renderDocument(room); err != nil || got != want {
		t.Fatalf("the room renders %q (%v), want the browser's %q", got, err, want)
	}
	write := openReadPoint(t, service, artifactID, room, crdt.NewClientID())
	read := readInSpeculation(t, service, write, room)
	if len(write.parked) != 0 {
		t.Errorf("the write's read point holds %d bytes of parked work once the room integrated it, want none", len(write.parked))
	}
	if read.err != nil {
		t.Fatalf("read the write's tree after filler: %v", read.err)
	}
	if got, err := documentMarkdownValid(read.tree); err != nil || got != want {
		t.Errorf("the write's read renders %q (%v), want the room's %q", got, err, want)
	}
	if got, want := read.vector, room.StateVector(); !maps.Equal(got, want) {
		t.Errorf("the write's read stands at %v, want the room's %v", got, want)
	}
	if got := renderedWith(t, crdt.EncodeStateAsUpdateV1(room, nil), write.parked); got != want {
		t.Errorf("the room's state with the write's parked work renders %q, want the room's %q", got, want)
	}
}

func peerAppend(t *testing.T, peer *crdt.Doc, markdown string) {
	t.Helper()
	tree, err := treeOf(peer)
	if err != nil {
		t.Fatalf("read the browser's document: %v", err)
	}
	edit := appendBlocks(t, markdown)
	fragment := peer.GetXmlFragment(fragmentName)
	peer.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, edit(tree)); err != nil {
			t.Errorf("edit the browser's document: %v", err)
		}
	})
}

func renderedWith(t *testing.T, state, later []byte) string {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode the copied state: %v", err)
	}
	if later != nil {
		if err := crdt.ApplyUpdateV1(doc, later, nil); err != nil {
			t.Fatalf("apply the edit that fills the gap: %v", err)
		}
	}
	markdown, err := renderDocument(doc)
	if err != nil {
		t.Fatalf("render the copy: %v", err)
	}
	return markdown
}
