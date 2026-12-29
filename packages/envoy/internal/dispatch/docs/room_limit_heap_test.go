//go:build !race

package docs

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// alternateRows is a run of n characters, every other one deleted, stored as the insert and then
// the deletes.
func alternateRows(n int) [][]byte {
	doc := crdt.New()
	run := crdt.NewYXmlText()
	insert := docspeer.Transact(doc, func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, strings.Repeat("ab", n/2), nil)
	})
	// The deletes are written out, since a run this long takes two minutes to delete from one by one:
	// no items, then one client's ranges, each a clock and a length. The paragraph and its text hold
	// the first two clocks.
	deletes := binary.AppendUvarint([]byte{0, 1}, uint64(doc.ClientID()))
	deletes = binary.AppendUvarint(deletes, uint64(n/2))
	for at := 1; at < n; at += 2 {
		deletes = append(binary.AppendUvarint(deletes, uint64(2+at)), 1)
	}
	return [][]byte{insert, deletes}
}

// openQuietPage opens a page that reads every frame and keeps none, so the test's heap holds no
// second copy of the document.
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
		{"500,000 characters, every other one deleted", func() [][]byte { return alternateRows(500_000) }},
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

	t.Run("18,000 characters typed one at a time and folded", func(t *testing.T) {
		const typed = 18_000
		database := storetest.Open(t)
		service, server := newTestServiceInstance(t, database)
		service.srv.RoomIdleTimeout = time.Hour
		id := createDocuments(t, database, 1)[0]
		storeRows(t, database, id, markdownRows(t, ""))
		before := heldHeap()
		openQuietPage(t, server.URL, id)
		typeCharacters(t, service, server.URL, id, typed)
		unfolded := covers(t, service, id, "typed", before)

		foldAgedRows(t, service, id)
		folded := covers(t, service, id, "folded", before)
		if folded >= unfolded {
			t.Errorf("the fold left the charge at %d of %d, want it lower", folded, unfolded)
		}

		editOnServer(t, service, id)
		waitForLandedAppends(t, service, id)
		foldAgedRows(t, service, id)
		if stored := storedBytes(t, service, id); stored > 2*typed {
			t.Fatalf("the second fold left %d bytes of rows, so it joined no run and its charge tests nothing", stored)
		}
		if again := covers(t, service, id, "folded again", before); again >= folded {
			t.Errorf("the second fold left the charge at %d of %d, want it lower", again, folded)
		}
		if service.srv.GetDoc(id) == nil {
			t.Error("the document closed, want it open throughout")
		}
	})
}

//nolint:paralleltest // it reads the heap of the whole process.
func TestWhatOneKeptDocumentTakes(t *testing.T) {
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	paragraph := strings.TrimSpace(strings.Repeat("A sentence of the prose that agents and people write in a specification here. ", 6)) + "\n\n"
	for _, size := range []int{30 << 10, 100 << 10, 1 << 20} {
		t.Run(fmt.Sprintf("%d KiB", size>>10), func(t *testing.T) {
			database := storetest.Open(t)
			service, _ := newIdleClockService(t, database)
			id := createDocuments(t, database, 1)[0]
			storeRows(t, database, id, markdownRows(t, strings.Repeat(paragraph, size/len(paragraph))))
			before := heldHeap()
			openByRead(t, service, id)
			if err := joinedWrite(service, func(ctx context.Context) error {
				ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "An agent's edit."}}
				if _, err := service.ApplyOps(ctx, id, ops, agent, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, id, agent)
				return err
			}); err != nil {
				t.Fatalf("edit the document: %v", err)
			}
			settleCurrentGeneration(t, service, id)
			held, charge := heldHeap()-before, chargeOf(service, id)
			requireOpen(t, service, id, "after an agent's edit and its save")
			t.Logf("KEPT|%d KiB of text|stored %d|heap %d|charged %d", size>>10, storedBytes(t, service, id), held, charge)
			if held > charge {
				t.Errorf("the document holds %d bytes of heap and is charged %d, want at least what it holds", held, charge)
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

// typeCharacters types n characters one at a time on a page of its own, which then leaves and
// takes its copy of the document with it.
func typeCharacters(t *testing.T, service *Service, serverURL, id string, n int) {
	t.Helper()
	page := connectWriter(t, serverURL, id, "alice")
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
	client := page.Doc.ClientID()
	want := page.Doc.StateVector()[client]
	testwait.Until(t, "the room to hold what the page typed", func() (uint64, bool) {
		held := service.srv.GetDoc(id).StateVector()[client]
		return held, held == want
	})
	page.Close()
	<-page.Ended
	page.Doc = nil
}
