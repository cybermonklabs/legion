//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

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
	service.compactions.hold(ctx)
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
	if !resident {
		return fixture
	}
	if err := service.warmLiveDocument(ctx, fixture.artifactID); err != nil {
		tb.Fatalf("load the document's room: %v", err)
	}
	fixture.live = service.srv.GetDoc(fixture.artifactID)
	if fixture.live == nil {
		tb.Fatal("the document's room is not resident after its load")
	}
	fixture.writer = history.final.Clone(crdt.WithClientID(costBenchWriterClient))
	testcleanup.Add(tb, fixture.writer.Destroy)
	fixture.texts = costBenchTexts(tb, fixture.writer)
	return fixture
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
