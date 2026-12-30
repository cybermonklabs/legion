//go:build !race

package docs

import (
	"context"
	"encoding/binary"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldHeap() int64 {
	held := int64(math.MaxInt64)
	for range 3 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		held = min(held, int64(stats.HeapAlloc))
	}
	return held
}

func alternateRows(writers, n int) [][]byte {
	rows := make([][]byte, 0, 2*writers)
	for range writers {
		doc := crdt.New()
		run := crdt.NewYXmlText()
		insert := docspeer.Transact(doc, func(txn *crdt.Transaction) {
			paragraph := crdt.NewYXmlElement("paragraph")
			txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, strings.Repeat("ab", n/2), nil)
		})
		deletes := binary.AppendUvarint([]byte{0, 1}, uint64(doc.ClientID()))
		deletes = binary.AppendUvarint(deletes, uint64(n/2))
		for at := 1; at < n; at += 2 {
			deletes = append(binary.AppendUvarint(deletes, uint64(2+at)), 1)
		}
		rows = append(rows, insert, deletes)
	}
	return rows
}

func openQuietPage(t *testing.T, serverURL, id string) *gws.Conn {
	t.Helper()
	page := admitSocket(t, serverURL, id, "a page on the document")
	go func() {
		for {
			if _, _, err := page.NextReader(); err != nil {
				return
			}
		}
	}()
	return page
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestDocumentsThatOpenTogetherStayWithinTheLimit(t *testing.T) {
	const pages, fit = 6, 2
	service, server := newTestServiceInstance(t, storetest.Open(t))
	service.srv.RoomIdleTimeout = time.Hour
	ids := headingDocuments(t, service, 4096, pages, fit)
	reserved := make(chan struct {
		id     string
		charge int64
	}, pages)
	service.afterSocketIssueRead = func(room string) {
		reserved <- struct {
			id     string
			charge int64
		}{room, chargeOf(service, room)}
	}
	before := heldHeap()

	dials := make([]<-chan openedSocket, 0, pages)
	for _, id := range ids {
		dials = append(dials, dialSocketAsync(t, server.URL, id))
	}
	open := 0
	for _, dial := range dials {
		page := testwait.Receive(t, "a page's socket to open", dial)
		if page.err != nil {
			t.Fatalf("open a page: %v", page.err)
		}
		testcleanup.Add(t, func() { _ = page.connection.Close() })
		_ = page.connection.SetReadDeadline(socketDeadline(t))
		if _, _, err := page.connection.ReadMessage(); err == nil {
			open++
		}
	}
	if live := len(service.srv.Rooms()); open != fit || live != fit {
		t.Errorf("%d pages opened %d documents at once: %d pages and %d documents are open, want %d", pages, pages, open, live, fit)
	}
	held, charged, limit := heldHeap()-before, chargedSum(service), service.roomSlots.limit
	t.Logf("TOGETHER|charged %d|heap %d|limit %d", charged, held, limit)
	if charged > limit || held > charged {
		t.Errorf("the open documents hold %d and are charged %d, want no more than the charge, within the limit of %d", held, charged, limit)
	}
	for range fit {
		before := testwait.Receive(t, "an admitted page's charge before the load", reserved)
		if after := chargeOf(service, before.id); after > before.charge {
			t.Errorf("document %s is charged %d once loaded, above the %d it was charged before the load", before.id, after, before.charge)
		}
	}
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestTheChargeOfAnOpenDocumentCoversItsHeap(t *testing.T) {
	covers := func(t *testing.T, service *Service, id, when string, before int64) (charge int64) {
		t.Helper()
		waitForLandedAppends(t, service, id)
		held := heldHeap() - before
		charge = chargeOf(service, id)
		t.Logf("CHARGE|%s|%s|stored %d|heap %d|charged %d", t.Name(), when, storedBytes(t, service, id), held, charge)
		if held > charge {
			t.Errorf("%s, the document holds %d bytes of heap and is charged %d, want at least what it holds", when, held, charge)
		}
		return charge
	}
	for _, shape := range []struct {
		name string
		rows func() [][]byte
	}{
		{"a document at the element bound", func() [][]byte {
			const weight = 4
			return markdownRows(t, strings.Repeat("# a\n\n", pmdoc.MaxDocumentElements/weight))
		}},
		{"a paragraph of 1 MiB", func() [][]byte {
			return markdownRows(t, strings.Repeat("words of prose ", pmdoc.MaxDocumentBytes/15))
		}},
		{"500,000 characters, every other one deleted", func() [][]byte { return alternateRows(1, 500_000) }},
		{"150 writers of 126 characters each, every other one deleted", func() [][]byte { return alternateRows(150, 126) }},
		{"an empty document", func() [][]byte { return markdownRows(t, "") }},
	} {
		t.Run(shape.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			id := createDocuments(t, database, 1)[0]
			reserved := roomCharge(storeRows(t, database, id, shape.rows()))
			service.roomSlots.limit = 2 * reserved
			before := heldHeap()
			openQuietPage(t, server.URL, id)
			if charge := covers(t, service, id, "after its load", before); charge > reserved {
				t.Errorf("the load raised the charge from %d to %d", reserved, charge)
			}
			editOnServer(t, service, id)
			covers(t, service, id, "after an edit", before)
		})
	}

	const typed = 6_000
	for _, written := range []struct {
		name  string
		write func(t *testing.T, page *docstest.Peer)
		left  int64
	}{
		{"6,000 characters typed one at a time and folded", func(t *testing.T, page *docstest.Peer) { typeCharacters(t, page, typed) }, 2 * typed},
		{"one paste of 1 MB, 60 characters kept", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 1, 1_000_000) }, 1_000},
		{"20 pastes of 400 KB, 60 characters kept of each", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 20, 400_000) }, 10_000},
		{"20 pastes of 400 KB, each in one update with the delete that keeps 60 characters", func(t *testing.T, page *docstest.Peer) { pasteTrimmed(t, page, 20, 400_000) }, 10_000},
		{"200 pastes just past a size class, 60 characters kept of each", func(t *testing.T, page *docstest.Peer) { pasteAndTrim(t, page, 200, 32<<10+1) }, 50_000},
	} {
		t.Run(written.name, func(t *testing.T) {
			database := storetest.Open(t)
			service, server := newTestServiceInstance(t, database)
			service.srv.RoomIdleTimeout = time.Hour
			id := createDocuments(t, database, 1)[0]
			storeRows(t, database, id, markdownRows(t, ""))
			before := heldHeap()
			openQuietPage(t, server.URL, id)
			writeAsPage(t, service, server.URL, id, written.write)
			unfolded := covers(t, service, id, "written", before)

			foldAgedRows(t, service, id)
			rereadRooms(t, service)
			if stored := storedBytes(t, service, id); stored > written.left {
				t.Fatalf("the fold left %d bytes of rows, want at most %d, so its charge tests nothing", stored, written.left)
			}
			if folded := covers(t, service, id, "folded", before); folded >= unfolded {
				t.Errorf("the fold left the charge at %d of %d, want it lower", folded, unfolded)
			}
			if service.srv.GetDoc(id) == nil {
				t.Error("the document closed, want it open throughout")
			}
		})
	}
}

func editOnServer(t *testing.T, service *Service, id string) {
	t.Helper()
	if err := service.srv.Apply(withOwnerVerified(context.Background()), id, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(limitParagraph("x"))
	}); err != nil {
		t.Fatalf("edit the document: %v", err)
	}
}

func typeCharacters(t *testing.T, page *docstest.Peer, n int) {
	t.Helper()
	run := crdt.NewYXmlText()
	if _, err := page.Send(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, run)
	}); err != nil {
		t.Fatalf("open a paragraph: %v", err)
	}
	for index := range n {
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Insert(txn, index, "a", nil) }); err != nil {
			t.Fatalf("type character %d: %v", index, err)
		}
	}
}

func pasteAndTrim(t *testing.T, page *docstest.Peer, pastes, size int) {
	t.Helper()
	const kept = 60
	for index := range pastes {
		run := crdt.NewYXmlText()
		if _, err := page.Send(func(txn *crdt.Transaction) {
			paragraph := crdt.NewYXmlElement("paragraph")
			txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, strings.Repeat("a", size), nil)
		}); err != nil {
			t.Fatalf("paste %d: %v", index, err)
		}
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Delete(txn, kept, size-kept) }); err != nil {
			t.Fatalf("trim paste %d: %v", index, err)
		}
	}
}

func pasteTrimmed(t *testing.T, page *docstest.Peer, pastes, size int) {
	t.Helper()
	for index := range pastes {
		if err := page.Write(ygsync.EncodeUpdate(trimmedPaste(t, page.Doc, strings.Repeat("a", size)))); err != nil {
			t.Fatalf("send paste %d with its delete: %v", index, err)
		}
	}
}

func writeAsPage(t *testing.T, service *Service, serverURL, id string, write func(t *testing.T, page *docstest.Peer)) {
	t.Helper()
	page := connectWriter(t, serverURL, id, "alice")
	write(t, page)
	client := page.Doc.ClientID()
	want := page.Doc.StateVector()[client]
	testwait.Until(t, "the room to hold what the page wrote", func() (uint64, bool) {
		held := service.srv.GetDoc(id).StateVector()[client]
		return held, held == want
	})
	page.Close()
	<-page.Ended
	page.Doc = nil
}
