package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The benchmarks in this file measure what the page update check costs. BenchmarkPageUpdateCheck
// times the check on a page's update; BenchmarkDurableApplies and BenchmarkMarkedLoads time the
// applies the check leaves unjudged, which a build without the check runs as well, so that each
// is compared with that build's time. BenchmarkDurableApplies calls only what a build without the
// check has. BenchmarkPageUpdateCheck and BenchmarkMarkedLoads also call installPageUpdateCheck
// and onRoomReady, which such a build lacks: on its checkout they are no-ops, which is what that
// build does at those two points of a room's load. BenchmarkCatchUpCostProbe counts the
// connections a room's catch-up and its load take on either build; no bound of the comparison
// reads it.

const (
	// costBenchBlocks is the number of top-level blocks of the large document.
	costBenchBlocks = 5000
	// costBenchManyClients is the number of page clients that edited the document of many clients.
	costBenchManyClients = 1000
	// costBenchYoungRows is the number of rows stored after the history's compacted row.
	costBenchYoungRows = 15
	// costBenchCatchUpRows is the number of rows one catch-up of many rows applies.
	costBenchCatchUpRows = 100
	// costBenchRefusedRows is the number of later rows the refused page parked.
	costBenchRefusedRows = 20
	// costBenchRefusedBlock is the requirement the refused page put a list in.
	costBenchRefusedBlock = 1001
	// costBenchPendingBlock is where the predecessor that no process stored put its requirement.
	costBenchPendingBlock = 3001
)

// The Yjs clients of the benchmarks' documents, apart from the seed's.
const (
	costBenchClient            crdt.ClientID = 600_000_000 // the first of the history's page clients
	costBenchYoungClient       crdt.ClientID = 700_000_001 // the page that wrote the young rows
	costBenchWriterClient      crdt.ClientID = 700_000_002 // another process's page, or a live write
	costBenchPageClient        crdt.ClientID = 700_000_003 // the page whose updates the check judges
	costBenchRefusedClient     crdt.ClientID = 700_000_004 // the page whose update was refused
	costBenchPredecessorClient crdt.ClientID = 700_000_005 // the page whose update no process stored
	costBenchGuardedClient     crdt.ClientID = 700_000_006 // the page whose update waits for it
)

// costBenchMarkerStatement stores the guarded ranges of the row at version $2 of document $1, as a
// guarded append stores them with its row.
const costBenchMarkerStatement = `
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select $1::uuid, $2::bigint, client, clock, length
	from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)`

// pageUpdateCheckPage is the origin a page's updates apply under, as ygo applies a page's frame
// under its peer.
type pageUpdateCheckPage struct{ name string }

// BenchmarkPageUpdateCheck measures what the page update check adds to a page's one-character
// update. Each op is one update that a page's socket hands its room (Service.onPeerUpdate, with
// the apply ygo runs for a page's frame, crdt.ApplyUpdateV1Outcome under the page's origin), into
// a document of 50 or of 5,000 typed and plain blocks, with the check installed as a room's load
// installs it (check) and without it (none). The updates alternate between the paragraph of a
// requirement and a plain paragraph in the middle of the document. Run it with -benchtime 1000x:
// the check costs what the update changes, so (check - none) at 5,000 blocks is at most twice
// (check - none) at 50.
//
// The service's store counts each statement its pool runs, and a run fails on any statement
// during its updates or its refusal: the check makes no database query. After its updates each
// run sends an update that puts a list in the requirement, which the check must refuse and which
// applies without it, so a run cannot measure a check that is not there.
func BenchmarkPageUpdateCheck(b *testing.B) {
	database := storetest.Open(b)
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(b, database.Pool, counter, nil)}
	service := &Service{store: traced, logger: slog.New(slog.DiscardHandler)}
	for _, blocks := range []int{50, costBenchBlocks} {
		seed := costBenchSeedOf(b, blocks)
		b.Run(fmt.Sprintf("blocks=%d", blocks), func(b *testing.B) {
			for _, check := range []bool{true, false} {
				name := "none"
				if check {
					name = "check"
				}
				b.Run(name, func(b *testing.B) {
					runPageUpdateCheck(b, service, traced, counter, seed, blocks, check)
				})
			}
		})
	}
}

func runPageUpdateCheck(b *testing.B, service *Service, traced *store.Store, counter *storetest.StatementCounter, seed []byte, blocks int, check bool) {
	room := fmt.Sprintf("page-update-check-%d", blocks)
	doc := newDocumentCopy()
	testcleanup.Add(b, doc.Destroy)
	if err := decodeStoredState(doc, seed); err != nil {
		b.Fatal(err)
	}
	writer := doc.Clone(crdt.WithClientID(costBenchPageClient))
	testcleanup.Add(b, writer.Destroy)
	if check {
		service.installPageUpdateCheck(room, doc, &roomRendering{})
	}
	// typed is a requirement (costBenchMarkdown) and typed+1 a plain paragraph.
	typed := blocks/10*5 + 1
	requirement := costBenchBlock(b, writer, typed)
	if requirement.NodeName != "requirement" {
		b.Fatalf("block %d is a %s, want a requirement", typed, requirement.NodeName)
	}
	targets := []*crdt.YXmlText{costBenchText(b, writer, typed), costBenchText(b, writer, typed+1)}
	updates := make([][]byte, b.N)
	for index := range updates {
		text := targets[index%len(targets)]
		updates[index] = docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), "x", nil) })
	}
	invalid := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		requirement.InsertElement(tx, requirement.Len(), crdt.NewYXmlElement("bullet_list"))
	})
	page := &pageUpdateCheckPage{name: room}
	info := websocket.PeerUpdateInfo{Room: room, Doc: doc, Origin: page, Context: context.Background()}
	send := func(update []byte) error {
		info.Update = update
		return service.onPeerUpdate(info, func() error {
			_, err := crdt.ApplyUpdateV1Outcome(doc, update, page)
			return err
		})
	}
	runtime.GC()
	before := counter.Count()
	b.ReportAllocs()
	b.ResetTimer()
	for _, update := range updates {
		if err := send(update); err != nil {
			b.Fatalf("page update refused: %v", err)
		}
	}
	b.StopTimer()
	if got := doc.StateVector()[costBenchPageClient]; got != uint64(b.N) {
		b.Fatalf("the document holds %d of the page's %d characters", got, b.N)
	}
	err := send(invalid)
	var refusal *websocket.PeerClose
	if refused := errors.As(err, &refusal); refused != check || (!check && err != nil) {
		b.Fatalf("a list in a requirement with check=%t: %v", check, err)
	}
	queries := counter.Count() - before
	b.ReportMetric(float64(queries)/float64(b.N), "queries/op")
	if queries != 0 {
		b.Fatalf("the page updates made %d database queries, want none", queries)
	}
	// The counter is live: the pool it traces counts this statement.
	if _, err := traced.Pool.Exec(context.Background(), `select 1`); err != nil {
		b.Fatal(err)
	}
	if counter.Count() != before+1 {
		b.Fatal("the statement counter did not count its control query")
	}
}

// BenchmarkDurableApplies measures the applies a room makes of what is durable already, which the
// page update check leaves unjudged, on a document of 5,000 typed and plain blocks with no guarded
// marker, the case of every document until a page parks. Its history is one compacted row, which
// holds the seed and one edit by each of 1 or of 1,000 page clients (clients=N), and 15 rows
// stored after it, one edit each.
//
//   - load: what a room's load runs (servicePersistenceAdapter.LoadDoc, which reads and folds the
//     rows, and the room's decode of the state it read, bootstrapLoadedState).
//   - catch-up-batch: a resident room's catch-up (catchUpRoom) of 100 rows that another process
//     stored, one character each in another block.
//   - catch-up-row: the catch-up of one such row, which is how another process's update reaches
//     this process's room.
//   - live-write: the publish of a committed live write into its room (publishLiveUpdate), one
//     sentence in one block, which the write stored first.
//
// Each op's rows are stored before its timer starts, through a store of no service, as another
// process stores them. It uses only what a build without the check has, so the same file runs on
// both builds, and each median is compared with that build's. A resident room counts the commits
// ygo's persistence observer sees toward Server.CompactEvery (200), so the resident ops run at
// most 100 iterations (-benchtime 100x): their room compacts nothing under them.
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
				// The fixture is built by the sub-benchmark's first run and kept for its later one.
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

// BenchmarkMarkedLoads measures a room's load (load-marked) and a cold read (cold-read-marked,
// foldDocument, the read of a document no room holds) of the history BenchmarkDurableApplies
// loads with one client, followed by rows a page's update parked: 20 rows of a page whose earlier
// update the check refused, so that each waits for that update, and one row of a page whose update
// waits for another page's, which no process stored. A build with the check stores those rows with
// their guarded markers and reads them through the markers: the room's load cuts the marked rows
// and restores their part in OnRoomReady (onRoomReady), and the cold read lands the complete
// groups of that part on its own document. A build without the check stores and reads the same
// rows unmarked. Each median is compared with that build's.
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

// BenchmarkCatchUpCostProbe counts the connections a room's catch-up, its load and the publish of a
// live write into it take from the service's store, on the one-client history
// BenchmarkDurableApplies stores:
//
//   - catch-up-row: BenchmarkDurableApplies' catch-up-row, a resident room's catch-up of one row
//     that another process stored, which is how another process's update reaches this room.
//   - catch-up-row-guarded: the same, in a room whose history also holds the rows of
//     BenchmarkMarkedLoads, stored before the room loads, so that on a build with the check the
//     room holds guarded ranges and its catch-up reads their markers.
//   - load: BenchmarkDurableApplies' load (loadOnce).
//   - load-guarded: BenchmarkMarkedLoads' load-marked, a load that installs the check and restores
//     the guarded parts, of a history like catch-up-row-guarded's.
//   - live-write-guarded: BenchmarkDurableApplies' live-write, the publish of a committed live
//     write (publishLiveUpdate) into a resident room of a history like catch-up-row-guarded's.
//
// Each reports acquires/op: how many connections the store's shared, document-room and
// room-append pools (store.Pool.Use) were given back across the timed calls alone, over b.N. A
// connection the service's own background work gives back during a call is counted too, so a
// fraction of one is not the call's. Like BenchmarkDurableApplies' resident ops, the resident ops
// run at -benchtime 100x: one iteration on the framework's first call and 100 on its second, below
// Server.CompactEvery, so their room compacts nothing under them.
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

// guardedFixture makes the fixture of a probe row on history whose rows also hold
// BenchmarkMarkedLoads' rows, stored before the room loads, its room resident when resident.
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

// durableFixture is one stored document and the service that reads it. other is a store of no
// service, which stores what another process or a live write's transaction stores. For a resident
// op, live is the document's room and writer a page of another process that types into it, in a
// block it picks with next.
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
		if err := docstest.Shutdown(tb, context.Background(), service); err != nil {
			tb.Errorf("shut down the cost benchmark's service: %v", err)
		}
	})
	// A compaction would fold the rows an op reads; the queue takes no note while paused.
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

// makeResident loads the document's room, which a resident op applies to, and makes the writer
// from history.final, the document every row of history makes.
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

// edits makes count updates of the writer, each inserting text at the end of another block.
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

// loadStoredRoom runs what room's load runs before its observers exist: the persistence
// adapter's read and fold of the stored rows, and the room's decode of the state it read into the
// room's new document. It returns that document and the state. It is in this file, not beside
// BenchmarkRoomLoad, because the cost comparison copies only this file onto the checkout of the
// build without the check that it times against (0f314663).
func loadStoredRoom(tb testing.TB, s *Service, room string) (*crdt.Doc, []byte) {
	adapter := &servicePersistenceAdapter{store: s.persistence, service: s}
	if _, err := adapter.LoadDoc(room); err != nil {
		tb.Fatal(err)
	}
	state := s.takeLoadedState(room)
	if len(state) == 0 {
		tb.Fatal("the load read no state")
	}
	doc := newDocumentCopy()
	if err := s.bootstrapLoadedState(room, doc, state); err != nil {
		tb.Fatal(err)
	}
	return doc, state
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
		if err := f.service.publishLiveUpdate(f.artifactID, update, version, publishedRendering{}, nil); err != nil {
			b.Fatalf("publish the live write: %v", err)
		}
	}
	b.StopTimer()
	f.requireCurrent(b)
}

// probe runs op b.N times, after prepare each time, with the timer running for op alone, and
// reports acquires/op (BenchmarkCatchUpCostProbe).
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

// probeCatchUp is catchUp of one row, counting its acquisitions (probe).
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

// probeLoad is load, counting its acquisitions (probe).
func (f *durableFixture) probeLoad(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	f.probe(b, func() {}, func() { f.loadOnce(b) })
	b.ReportMetric(float64(f.rows), "rows/op")
}

// probeLoadGuarded is the op loadMarked times, counting its acquisitions (probe).
func (f *durableFixture) probeLoadGuarded(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != nil {
		b.Fatal("the document's room is resident")
	}
	f.probe(b, func() {}, func() {
		doc := f.loadOnce(b)
		f.service.installPageUpdateCheck(f.artifactID, doc, &roomRendering{})
		f.service.onRoomReady(f.artifactID, doc)
	})
	if f.service.roomFailed(f.artifactID) {
		b.Fatal("the load failed the document's room")
	}
	b.ReportMetric(float64(f.rows), "rows/op")
}

// probeLiveWrite is liveWrite, counting its acquisitions (probe).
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
		if err := f.service.publishLiveUpdate(f.artifactID, update, version, publishedRendering{}, nil); err != nil {
			b.Fatalf("publish the live write: %v", err)
		}
	})
	f.requireCurrent(b)
}

// requireCurrent fails b unless the room an op applied to is still resident and holds every edit
// of the writer.
func (f *durableFixture) requireCurrent(b *testing.B) {
	if f.service.srv.GetDoc(f.artifactID) != f.live {
		b.Fatal("the document's room was replaced while the benchmark applied to it")
	}
	if got, want := f.live.StateVector()[costBenchWriterClient], f.writer.StateVector()[costBenchWriterClient]; got != want {
		b.Fatalf("the room holds the writer's clocks through %d, want %d", got, want)
	}
}

// storeMarkedRows stores the rows a page's update parked after the document's history, as each
// build stores them: unmarked (AppendParkedUpdate), and with their guarded markers where the
// database has the table that holds them, as a guarded append stores a row and its markers.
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
		// A room's load installs the check once its observers exist, and ygo then calls
		// OnRoomReady (onLoadDocument, onRoomReady).
		f.service.installPageUpdateCheck(f.artifactID, doc, &roomRendering{})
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
		fold, err := f.service.foldDocument(ctx, f.artifactID)
		if err != nil || fold.treeErr != nil || fold.tree == nil {
			b.Fatalf("cold read: %v, %v", err, fold.treeErr)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(f.rows), "rows/op")
	b.ReportMetric(float64(f.markers), "markers/op")
}

// costBenchMarkdown is a document of blocks top-level blocks, typed and plain: of each five, a
// requirement and a check, each holding one paragraph, and three plain paragraphs, one of each 50
// of which is a heading.
func costBenchMarkdown(blocks int) string {
	var out strings.Builder
	for index := range blocks {
		switch {
		case index%5 == 1:
			fmt.Fprintf(&out, ":::requirement{#r%d}\nRequirement %d holds the text it was given.\n:::\n\n", index, index)
		case index%5 == 3:
			fmt.Fprintf(&out, ":::check{#c%d}\nCheck %d reads that text back.\n:::\n\n", index, index)
		case index%50 == 0:
			fmt.Fprintf(&out, "## Section %d\n\n", index/50)
		default:
			fmt.Fprintf(&out, "Paragraph %d keeps a plain line of text.\n\n", index)
		}
	}
	return out.String()
}

// costBenchSeeds holds, by block count, the seed of costBenchMarkdown: the document's first
// update, as the server encodes a new document. Benchmarks run one at a time; the mutex keeps the
// cache sound regardless.
var costBenchSeeds struct {
	sync.Mutex
	bySize map[int][]byte
}

func costBenchSeedOf(tb testing.TB, blocks int) []byte {
	tb.Helper()
	costBenchSeeds.Lock()
	defer costBenchSeeds.Unlock()
	if seed, ok := costBenchSeeds.bySize[blocks]; ok {
		return seed
	}
	tree, err := pmdoc.Parse(costBenchMarkdown(blocks))
	if err != nil {
		tb.Fatalf("parse the benchmark document: %v", err)
	}
	seed, err := encodeDocumentTree(tree)
	if err != nil {
		tb.Fatalf("encode the benchmark document: %v", err)
	}
	doc := newDocumentCopy()
	defer doc.Destroy()
	if err := decodeStoredState(doc, seed); err != nil {
		tb.Fatal(err)
	}
	if got := doc.GetXmlFragment(fragmentName).Len(); got != blocks {
		tb.Fatalf("the benchmark document holds %d blocks, want %d", got, blocks)
	}
	if costBenchSeeds.bySize == nil {
		costBenchSeeds.bySize = make(map[int][]byte)
	}
	costBenchSeeds.bySize[blocks] = seed
	return seed
}

// costBenchHistory is the stored history of the 5,000-block document: rows[0] is the compacted
// row, the seed with one edit by each page client, and each later row one edit of the young
// client. final is the document all of them make.
type costBenchHistory struct {
	rows  [][]byte
	final *crdt.Doc
}

// costBenchHistories holds, by client count, each history a benchmark built in this process.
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
	// Each client edits its own block of the seed, as a page does that typed into a document
	// other pages typed into as well: client c is a clone of the seed under its own id.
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

// costBenchMarkedRows are the rows a page's update parked on the one-client history. refused are
// the later updates of a page whose update the check refused at the socket, which put a list in a
// requirement: each types into that list, so each waits for the refused update, which no process
// stored. pending is a page's update that types into a requirement another page created, whose
// update no process stored either.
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

// costBenchBlock is doc's top-level element at index.
func costBenchBlock(tb testing.TB, doc *crdt.Doc, index int) *crdt.YXmlElement {
	tb.Helper()
	var found *crdt.YXmlElement
	doc.GetXmlFragment(fragmentName).EachChild(func(at int, child crdt.XMLNode) bool {
		if at != index {
			return true
		}
		found, _ = child.(*crdt.YXmlElement)
		return false
	})
	if found == nil {
		tb.Fatalf("the document has no element at block %d", index)
	}
	return found
}

// costBenchText is the first text of doc's top-level block at index.
func costBenchText(tb testing.TB, doc *crdt.Doc, index int) *crdt.YXmlText {
	tb.Helper()
	text := crafted.FirstText(&costBenchBlock(tb, doc, index).YXmlFragment)
	if text == nil {
		tb.Fatalf("block %d holds no text", index)
	}
	return text
}

// costBenchTexts is the first text of each of doc's top-level blocks, in order.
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

// BenchmarkAdmitDocumentOnAResidentRoom is one socket's admission of a resident room's document
// (admitDocument) by a page of this build: the rendering state's verdict and required version, the
// tree the room holds, and the document's stored read floor, one primary-key read. Neither the
// merge base nor any earlier benchmark measures it, so a run records its ns/op and allocs/op alone.
func BenchmarkAdmitDocumentOnAResidentRoom(b *testing.B) {
	ctx := context.Background()
	database := storetest.Open(b)
	room := createIssueDocument(b, database, 1, pageCheckSeed)
	tree, err := pmdoc.Parse(pageCheckSeed)
	if err != nil {
		b.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(ctx, room, update); err != nil {
		b.Fatal(err)
	}
	service := New(testServiceDeps(database))
	service.srv.RoomIdleTimeout = heldRoomIdleTimeout
	testcleanup.Add(b, func() {
		if err := service.Shutdown(ctx); err != nil {
			b.Errorf("shutdown document service: %v", err)
		}
	})
	if err := service.warmLiveDocument(ctx, room); err != nil {
		b.Fatalf("load the room: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		withdraw, _, err := service.admitDocument(ctx, room, pmdoc.SchemaVersion())
		if err != nil {
			b.Fatal(err)
		}
		withdraw()
	}
}
