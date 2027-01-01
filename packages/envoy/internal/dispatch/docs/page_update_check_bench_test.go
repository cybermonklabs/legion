//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const costBenchMarkerStatement = `
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select $1::uuid, $2::bigint, client, clock, length
	from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)`

func BenchmarkDurableApplies(b *testing.B) {
	database := storetest.Open(b)
	for _, op := range []struct {
		name     string
		resident bool
		run      func(*durableFixture, *testing.B)
	}{
		{"load", false, (*durableFixture).load},
		{"catch-up-batch", true, func(f *durableFixture, b *testing.B) { f.catchUp(b, costBenchCatchUpRows) }},
		{"catch-up-row", true, func(f *durableFixture, b *testing.B) { f.catchUp(b, 1) }},
		{"live-write", true, (*durableFixture).liveWrite},
	} {
		b.Run(op.name, func(b *testing.B) {
			for _, clients := range []int{1, costBenchManyClients} {
				var fixture *durableFixture
				var cleanups []func()
				b.Run(fmt.Sprintf("clients=%d", clients), func(b *testing.B) {
					if fixture == nil {
						fixture = newDurableFixture(roomLoadFixtureTB{TB: b, cleanups: &cleanups}, database, costBenchHistoryOf(b, clients), op.resident)
					}
					op.run(fixture, b)
				})
				runCostBenchCleanups(cleanups)
			}
		})
	}
}

func BenchmarkMarkedLoads(b *testing.B) {
	database := storetest.Open(b)
	for _, op := range []struct {
		name string
		run  func(*durableFixture, *testing.B)
	}{
		{"load-marked", (*durableFixture).loadMarked},
		{"cold-read-marked", (*durableFixture).coldRead},
	} {
		var fixture *durableFixture
		var cleanups []func()
		b.Run(op.name, func(b *testing.B) {
			if fixture == nil {
				tb := roomLoadFixtureTB{TB: b, cleanups: &cleanups}
				fixture = newDurableFixture(tb, database, costBenchHistoryOf(b, 1), false)
				fixture.storeMarkedRows(tb, database, costBenchMarkedRowsOf(b))
			}
			op.run(fixture, b)
		})
		runCostBenchCleanups(cleanups)
	}
}

func BenchmarkCatchUpCostProbe(b *testing.B) {
	database := storetest.Open(b)
	history := costBenchHistoryOf(b, 1)
	for _, op := range []struct {
		name    string
		fixture func(testing.TB) *durableFixture
		run     func(*durableFixture, *testing.B)
	}{
		{"catch-up-row", func(tb testing.TB) *durableFixture {
			return newDurableFixture(tb, database, history, true)
		}, (*durableFixture).probeCatchUp},
		{"catch-up-row-guarded", guardedFixture(database, history, true), (*durableFixture).probeCatchUp},
		{"load", func(tb testing.TB) *durableFixture {
			return newDurableFixture(tb, database, history, false)
		}, (*durableFixture).probeLoad},
		{"load-guarded", guardedFixture(database, history, false), (*durableFixture).probeLoadGuarded},
		{"live-write-guarded", guardedFixture(database, history, true), (*durableFixture).probeLiveWrite},
	} {
		var fixture *durableFixture
		var cleanups []func()
		b.Run(op.name, func(b *testing.B) {
			if fixture == nil {
				fixture = op.fixture(roomLoadFixtureTB{TB: b, cleanups: &cleanups})
			}
			op.run(fixture, b)
		})
		runCostBenchCleanups(cleanups)
	}
}

func guardedFixture(database *store.Store, history *costBenchHistory, resident bool) func(testing.TB) *durableFixture {
	return func(tb testing.TB) *durableFixture {
		fixture := newDurableFixture(tb, database, history, false)
		fixture.storeMarkedRows(tb, database, costBenchMarkedRowsOf(tb))
		if resident {
			fixture.makeResident(tb, history)
		}
		return fixture
	}
}

func runCostBenchCleanups(cleanups []func()) {
	for index := len(cleanups) - 1; index >= 0; index-- {
		cleanups[index]()
	}
}

type durableFixture struct {
	service    *Service
	other      *PgVersioned
	artifactID string
	rows       int
	markers    int
	live       *crdt.Doc
	writer     *crdt.Doc
	texts      []*crdt.YXmlText
	next       int
}

func newDurableFixture(tb testing.TB, database *store.Store, history *costBenchHistory, resident bool) *durableFixture {
	tb.Helper()
	ctx := context.Background()
	service := New(Deps{
		Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour,
		RoomIdleTimeout: time.Hour, Logger: slog.New(slog.DiscardHandler),
	})
	testcleanup.Add(tb, func() {
		drainToGiveUp(tb, service)
		if err := docstest.Shutdown(tb, context.Background(), service); err != nil {
			tb.Errorf("shut down the cost benchmark's service: %v", err)
		}
	})
	service.compactions.pause(ctx)
	fixture := &durableFixture{
		service:    service,
		other:      NewPgVersioned(database),
		artifactID: createIssueDocument(tb, database, 1, "Cost benchmark document.\n"),
	}
	for index, row := range history.rows {
		if _, err := fixture.other.AppendUpdate(ctx, fixture.artifactID, row); err != nil {
			tb.Fatalf("store row %d of the document's history: %v", index, err)
		}
	}
	fixture.rows = storedUpdateCount(tb, database, fixture.artifactID)
	if fixture.rows != len(history.rows) {
		tb.Fatalf("the document holds %d rows, want %d", fixture.rows, len(history.rows))
	}
	if resident {
		fixture.makeResident(tb, history)
	}
	return fixture
}

func (f *durableFixture) makeResident(tb testing.TB, history *costBenchHistory) {
	tb.Helper()
	if err := f.service.warmLiveDocument(context.Background(), f.artifactID); err != nil {
		tb.Fatalf("load the document's room: %v", err)
	}
	f.live = f.service.srv.GetDoc(f.artifactID)
	if f.live == nil {
		tb.Fatal("the document's room is not resident after its load")
	}
	f.writer = history.final.Clone(crdt.WithClientID(costBenchWriterClient))
	testcleanup.Add(tb, f.writer.Destroy)
	f.texts = costBenchTexts(tb, f.writer)
}

func (f *durableFixture) edits(count int, text string) []BrowserUpdate {
	updates := make([]BrowserUpdate, count)
	for index := range updates {
		target := f.texts[(f.next*997+13)%len(f.texts)]
		f.next++
		updates[index] = BrowserUpdate{
			Update:         docspeer.Transact(f.writer, func(tx *crdt.Transaction) { target.Insert(tx, target.Len(), text, nil) }),
			ContentChanged: true,
		}
	}
	return updates
}

func (f *durableFixture) loadOnce(b *testing.B) *crdt.Doc {
	doc, _ := loadStoredRoom(b, f.service, f.artifactID)
	return doc
}

func (f *durableFixture) load(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f.loadOnce(b)
	}
	b.StopTimer()
	b.ReportMetric(float64(f.rows), "rows/op")
}

func (f *durableFixture) catchUp(b *testing.B, rows int) {
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		if _, err := f.other.AppendUpdatesWithCredit(ctx, f.artifactID, f.edits(rows, "x")); err != nil {
			b.Fatalf("store another process's rows: %v", err)
		}
		b.StartTimer()
		outcome, err := f.service.catchUpRoom(ctx, f.service.store.Pool, f.artifactID, f.live)
		if err != nil || outcome != catchUpApplied {
			b.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
		}
	}
	b.StopTimer()
	f.requireCurrent(b)
	b.ReportMetric(float64(rows), "rows/op")
}

func (f *durableFixture) liveWrite(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		update := f.edits(1, " A published sentence.")[0].Update
		version, err := f.other.AppendUpdate(ctx, f.artifactID, update)
		if err != nil {
			b.Fatalf("store the live write: %v", err)
		}
		b.StartTimer()
		if err := f.service.publishLiveUpdate(f.artifactID, f.service.cursorOf(f.live).historyGeneration(), update, version, publishedRendering{}, nil); err != nil {
			b.Fatalf("publish the live write: %v", err)
		}
	}
	b.StopTimer()
	f.requireCurrent(b)
}

func (f *durableFixture) probe(b *testing.B, prepare, op func()) {
	pool := f.service.store.Pool
	var acquires int64
	b.ReportAllocs()
	b.ResetTimer()
	b.StopTimer()
	for range b.N {
		prepare()
		before := pool.Use().Returned
		b.StartTimer()
		op()
		b.StopTimer()
		acquires += pool.Use().Returned - before
	}
	b.ReportMetric(float64(acquires)/float64(b.N), "acquires/op")
}

func (f *durableFixture) probeCatchUp(b *testing.B) {
	ctx := context.Background()
	f.probe(b, func() {
		if _, err := f.other.AppendUpdatesWithCredit(ctx, f.artifactID, f.edits(1, "x")); err != nil {
			b.Fatalf("store another process's row: %v", err)
		}
	}, func() {
		outcome, err := f.service.catchUpRoom(ctx, f.service.store.Pool, f.artifactID, f.live)
		if err != nil || outcome != catchUpApplied {
			b.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
		}
	})
	f.requireCurrent(b)
	b.ReportMetric(1, "rows/op")
}

func (f *durableFixture) probeLoad(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	f.probe(b, func() {}, func() { f.loadOnce(b) })
	b.ReportMetric(float64(f.rows), "rows/op")
}

func (f *durableFixture) probeLoadGuarded(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	f.probe(b, func() {}, func() {
		doc := f.loadOnce(b)
		f.service.installPageUpdateCheck(f.artifactID, doc)
		f.service.onRoomReady(f.artifactID, doc)
	})
	if f.service.roomFailed(f.artifactID) {
		b.Fatal("the load failed the document's room")
	}
	b.ReportMetric(float64(f.rows), "rows/op")
}

func (f *durableFixture) probeLiveWrite(b *testing.B) {
	ctx := context.Background()
	var update []byte
	var version persistence.Version
	f.probe(b, func() {
		update = f.edits(1, " A published sentence.")[0].Update
		var err error
		if version, err = f.other.AppendUpdate(ctx, f.artifactID, update); err != nil {
			b.Fatalf("store the live write: %v", err)
		}
	}, func() {
		if err := f.service.publishLiveUpdate(f.artifactID, f.service.cursorOf(f.live).historyGeneration(), update, version, publishedRendering{}, nil); err != nil {
			b.Fatalf("publish the live write: %v", err)
		}
	})
	f.requireCurrent(b)
}

func (f *durableFixture) requireCurrent(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != f.live {
		b.Fatal("the document's room was replaced while the benchmark applied to it")
	}
	if got, want := f.live.StateVector()[costBenchWriterClient], f.writer.StateVector()[costBenchWriterClient]; got != want {
		b.Fatalf("the room holds the writer's clocks through %d, want %d", got, want)
	}
}

func (f *durableFixture) storeMarkedRows(tb testing.TB, database *store.Store, marked *costBenchMarkedRows) {
	tb.Helper()
	ctx := context.Background()
	var markers bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('doc_guarded_ranges') is not null`).Scan(&markers); err != nil {
		tb.Fatal(err)
	}
	rows := append(append([][]byte(nil), marked.refused...), marked.pending)
	for index, row := range rows {
		version, err := f.other.AppendParkedUpdate(ctx, f.artifactID, row)
		if err != nil {
			tb.Fatalf("store parked row %d: %v", index, err)
		}
		if markers {
			f.markers += storeCostBenchMarkers(tb, database, f.artifactID, version, row)
		}
	}
	f.rows = storedUpdateCount(tb, database, f.artifactID)
	if !markers {
		return
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_guarded_ranges where artifact_id = $1`, f.artifactID).Scan(&stored); err != nil {
		tb.Fatal(err)
	}
	if stored == 0 || stored != f.markers {
		tb.Fatalf("the document holds %d guarded markers, want %d", stored, f.markers)
	}
}

func storeCostBenchMarkers(tb testing.TB, database *store.Store, artifactID string, version persistence.Version, update []byte) int {
	tb.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		tb.Fatal(err)
	}
	var clients, clocks, lengths []int64
	for _, client := range ids.Inserts.Clients() {
		for _, span := range ids.Inserts.Ranges(client) {
			clients = append(clients, int64(uint64(client)))
			clocks = append(clocks, int64(span.Clock))
			lengths = append(lengths, int64(span.Len))
		}
	}
	if _, err := database.Pool.Exec(context.Background(), costBenchMarkerStatement, artifactID, int64(version), clients, clocks, lengths); err != nil {
		tb.Fatalf("store the guarded markers of row %d: %v", version, err)
	}
	return len(clients)
}

func (f *durableFixture) loadMarked(b *testing.B) {
	var doc *crdt.Doc
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		doc = f.loadOnce(b)
		f.service.installPageUpdateCheck(f.artifactID, doc)
		f.service.onRoomReady(f.artifactID, doc)
	}
	b.StopTimer()
	if f.service.roomFailed(f.artifactID) {
		b.Fatal("the load failed the document's room")
	}
	held := doc.StateVector()
	for _, client := range []crdt.ClientID{costBenchRefusedClient, costBenchPredecessorClient, costBenchGuardedClient} {
		if held[client] != 0 {
			b.Fatalf("the loaded room holds structs of client %d, which wait for an update no process stored", client)
		}
	}
	b.ReportMetric(float64(f.rows), "rows/op")
	b.ReportMetric(float64(f.markers), "markers/op")
}

func (f *durableFixture) coldRead(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fold, err := f.service.foldDocument(ctx, f.artifactID, pmdoc.ServedSchema())
		if err != nil || fold.treeErr != nil || fold.tree == nil {
			b.Fatalf("cold read: %v, %v", err, fold.treeErr)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(f.rows), "rows/op")
	b.ReportMetric(float64(f.markers), "markers/op")
}

type costBenchHistory struct {
	rows  [][]byte
	final *crdt.Doc
}

var costBenchHistories struct {
	sync.Mutex
	byClients map[int]*costBenchHistory
}

func costBenchHistoryOf(tb testing.TB, clients int) *costBenchHistory {
	tb.Helper()
	costBenchHistories.Lock()
	defer costBenchHistories.Unlock()
	if history, ok := costBenchHistories.byClients[clients]; ok {
		return history
	}
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, costBenchSeedOf(tb, costBenchBlocks)); err != nil {
		tb.Fatal(err)
	}
	edits := make([][]byte, 0, clients)
	for client := range clients {
		editor := doc.Clone(crdt.WithClientID(costBenchClient + crdt.ClientID(client)))
		text := costBenchText(tb, editor, client*costBenchBlocks/clients)
		edits = append(edits, docspeer.Transact(editor, func(tx *crdt.Transaction) {
			text.Insert(tx, text.Len(), fmt.Sprintf(" Client %d edited this.", client), nil)
		}))
		editor.Destroy()
	}
	for _, edit := range edits {
		if err := decodeStoredState(doc, edit); err != nil {
			tb.Fatal(err)
		}
	}
	history := &costBenchHistory{rows: [][]byte{crdt.EncodeStateAsUpdateV1(doc, nil)}, final: doc}
	young := doc.Clone(crdt.WithClientID(costBenchYoungClient))
	defer young.Destroy()
	texts := costBenchTexts(tb, young)
	for row := range costBenchYoungRows {
		text := texts[(row*331+17)%len(texts)]
		history.rows = append(history.rows, docspeer.Transact(young, func(tx *crdt.Transaction) {
			text.Insert(tx, text.Len(), fmt.Sprintf(" Young edit %d.", row), nil)
		}))
	}
	for _, row := range history.rows[1:] {
		if err := decodeStoredState(doc, row); err != nil {
			tb.Fatal(err)
		}
	}
	if got := doc.StateVector()[costBenchClient+crdt.ClientID(clients-1)]; got == 0 {
		tb.Fatal("the history holds no edit of its last client")
	}
	if costBenchHistories.byClients == nil {
		costBenchHistories.byClients = make(map[int]*costBenchHistory)
	}
	costBenchHistories.byClients[clients] = history
	return history
}

type costBenchMarkedRows struct {
	refused [][]byte
	pending []byte
}

var costBenchMarked struct {
	sync.Mutex
	rows *costBenchMarkedRows
}

func costBenchMarkedRowsOf(tb testing.TB) *costBenchMarkedRows {
	tb.Helper()
	costBenchMarked.Lock()
	defer costBenchMarked.Unlock()
	if costBenchMarked.rows != nil {
		return costBenchMarked.rows
	}
	final := costBenchHistoryOf(tb, 1).final
	marked := &costBenchMarkedRows{}

	refused := final.Clone(crdt.WithClientID(costBenchRefusedClient))
	defer refused.Destroy()
	requirement := costBenchBlock(tb, refused, costBenchRefusedBlock)
	if requirement.NodeName != "requirement" {
		tb.Fatalf("block %d is a %s, want a requirement", costBenchRefusedBlock, requirement.NodeName)
	}
	listText := crdt.NewYXmlText()
	docspeer.Transact(refused, func(tx *crdt.Transaction) {
		list := crdt.NewYXmlElement("bullet_list")
		requirement.InsertElement(tx, requirement.Len(), list)
		item := crdt.NewYXmlElement("list_item")
		list.InsertElement(tx, 0, item)
		paragraph := crdt.NewYXmlElement("paragraph")
		item.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, listText)
		listText.Insert(tx, 0, "A list the requirement never admits.", nil)
	})
	for range costBenchRefusedRows {
		marked.refused = append(marked.refused, docspeer.Transact(refused, func(tx *crdt.Transaction) {
			listText.Insert(tx, listText.Len(), "x", nil)
		}))
	}

	predecessor := final.Clone(crdt.WithClientID(costBenchPredecessorClient))
	defer predecessor.Destroy()
	fragment := predecessor.GetXmlFragment(fragmentName)
	created := crdt.NewYXmlElement("requirement")
	paragraph := crdt.NewYXmlElement("paragraph")
	run := crdt.NewYXmlText()
	creation := docspeer.Transact(predecessor, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, costBenchPendingBlock, created)
		created.SetAttribute(tx, pmdoc.BlockIDAttr, "pending-predecessor")
		created.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "A requirement whose page no process stored.", nil)
	})
	guarded := final.Clone(crdt.WithClientID(costBenchGuardedClient))
	defer guarded.Destroy()
	if err := decodeStoredState(guarded, creation); err != nil {
		tb.Fatal(err)
	}
	text := costBenchText(tb, guarded, costBenchPendingBlock)
	if !strings.HasPrefix(text.ToString(), "A requirement whose page") {
		tb.Fatalf("block %d reads %q, want the predecessor's requirement", costBenchPendingBlock, text.ToString())
	}
	marked.pending = docspeer.Transact(guarded, func(tx *crdt.Transaction) {
		text.Insert(tx, text.Len(), " Another page typed into it.", nil)
	})
	costBenchMarked.rows = marked
	return marked
}

func costBenchTexts(tb testing.TB, doc *crdt.Doc) []*crdt.YXmlText {
	tb.Helper()
	var texts []*crdt.YXmlText
	for index, child := range doc.GetXmlFragment(fragmentName).Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			tb.Fatalf("block %d is not an element", index)
		}
		text := crafted.FirstText(&element.YXmlFragment)
		if text == nil {
			tb.Fatalf("block %d holds no text", index)
		}
		texts = append(texts, text)
	}
	return texts
}
