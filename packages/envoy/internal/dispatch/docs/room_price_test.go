//go:build !race

package docs

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// priceShape is a document as the rows that store it, written by the client named.
type priceShape struct {
	name string
	rows func(t *testing.T) [][]byte
}

func markdownRows(markdown string) func(t *testing.T) [][]byte {
	return func(t *testing.T) [][]byte {
		t.Helper()
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("parse the shape: %v", err)
		}
		doc := crdt.New()
		return [][]byte{docstest.Transact(doc, func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, doc.GetXmlFragment(fragmentName), tree); err != nil {
				t.Errorf("write the shape: %v", err)
			}
		})}
	}
}

// alternateRows is a run of n characters in one paragraph, every other one deleted, stored as the
// insert and then the deletes.
func alternateRows(n int) func(t *testing.T) [][]byte {
	return func(t *testing.T) [][]byte {
		doc := crdt.New()
		run := crdt.NewYXmlText()
		insert := docstest.Transact(doc, func(txn *crdt.Transaction) {
			paragraph := crdt.NewYXmlElement("paragraph")
			doc.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, strings.Repeat("ab", n/2), nil)
		})
		deletes := docstest.Transact(doc, func(txn *crdt.Transaction) {
			for at := n - 1; at > 0; at -= 2 {
				run.Delete(txn, at, 1)
			}
		})
		return [][]byte{insert, deletes}
	}
}

func priceShapes() []priceShape {
	const elements = pmdoc.MaxDocumentElements
	return []priceShape{
		{"empty", markdownRows("")},
		{"headings at the element bound", markdownRows(strings.Repeat("# a\n\n", elements/4))},
		{"hard breaks at the element bound", markdownRows(strings.Repeat("a\\\n", elements/4))},
		{"one paragraph of 1 MiB", markdownRows(strings.Repeat("words of prose ", pmdoc.MaxDocumentBytes/15))},
		{"500,000 characters, every other deleted", alternateRows(500_000)},
		{"16,000 characters, every other deleted", alternateRows(16_000)},
		{"bold runs", markdownRows(strings.Repeat("**a** b ", elements/8))},
		{"table cells", markdownRows("| a | b |\n| - | - |\n" + strings.Repeat("| x | y |\n", elements/16))},
	}
}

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

func storeShape(t *testing.T, database *store.Store, id string, rows [][]byte) (stored int64) {
	t.Helper()
	for index, update := range rows {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into doc_updates (artifact_id, version, update, content_changed) values ($1, $2, $3, true)
			on conflict (artifact_id, version) do update set update = excluded.update
		`, id, index+1, update); err != nil {
			t.Fatalf("store the shape: %v", err)
		}
		stored += int64(len(update))
	}
	return stored
}

func TestMeasureRoomPrices(t *testing.T) {
	// Not parallel: it reads the whole process's heap.
	for _, shape := range priceShapes() {
		t.Run(shape.name, func(t *testing.T) {
			service, id := newPriceService(t)
			stored := storeShape(t, service.store, id, shape.rows(t))
			var encoded int
			if loaded, err := service.persistence.Load(context.Background(), id); err != nil {
				t.Fatalf("load the shape: %v", err)
			} else {
				encoded = len(loaded.Update)
			}
			before := heldHeap()
			if err := service.srv.Apply(context.Background(), id, func(*crdt.Doc, func(func(*crdt.Transaction))) {}); err != nil && service.srv.GetDoc(id) == nil {
				t.Fatalf("open the room: %v", err)
			}
			held := heldHeap() - before
			live := service.srv.GetDoc(id)
			if live == nil {
				t.Fatal("the room is not resident")
			}
			structs := live.StructCount()
			t.Logf("PRICE|%s|stored %d|encoded %d|heap %d|structs %d|per stored byte %.1f|per struct %.1f",
				shape.name, stored, encoded, held, structs, float64(held)/float64(max(stored, 1)), float64(held)/float64(max(structs, 1)))
			runtime.KeepAlive(live)
		})
	}
}

func TestMeasureTypedRoom(t *testing.T) {
	// Not parallel: it reads the whole process's heap.
	const typed = 18_000
	service, id := newPriceService(t)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	storeShape(t, service.store, id, markdownRows("")(t))
	before := heldHeap()
	page := connectBrowser(t, server.URL, id, "alice")
	run := crdt.NewYXmlText()
	if _, err := page.Send(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		page.Doc.GetXmlFragment(fragmentName).InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, run)
	}); err != nil {
		t.Fatalf("open a paragraph: %v", err)
	}
	report := func(when string) {
		waitForLandedAppends(t, service, id)
		var rows, stored int64
		if err := service.store.Pool.QueryRow(context.Background(),
			`select count(*), coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`, id).Scan(&rows, &stored); err != nil {
			t.Fatalf("read the stored rows: %v", err)
		}
		live := service.srv.GetDoc(id)
		pageStructs := 0
		if page.Doc != nil {
			pageStructs = page.Doc.StructCount()
		}
		t.Logf("TYPED|%s|rows %d|stored %d|room structs %d|page structs %d|heap of both %d",
			when, rows, stored, live.StructCount(), pageStructs, heldHeap()-before)
	}
	report("opened")
	for index := range typed {
		if _, err := page.Send(func(txn *crdt.Transaction) { run.Insert(txn, index, "a", nil) }); err != nil {
			t.Fatalf("type character %d: %v", index, err)
		}
	}
	waitFor(t, time.Minute, "the room to hold what the page typed", func() bool {
		return service.srv.GetDoc(id).StateVector()[page.Doc.ClientID()] == page.Doc.StateVector()[page.Doc.ClientID()]
	})
	report(fmt.Sprintf("typed %d", typed))
	page.Close()
	<-page.Ended
	page.Doc, run = nil, nil
	report("page gone")
	if _, err := service.persistence.Compact(context.Background(), id, 1); err != nil {
		t.Fatalf("fold the rows: %v", err)
	}
	report("folded")
}

func newPriceService(t *testing.T) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	id := createDocument(t, database, "")
	service := newTestServiceOn(t, database)
	service.srv.RoomIdleTimeout = time.Hour
	return service, id
}
