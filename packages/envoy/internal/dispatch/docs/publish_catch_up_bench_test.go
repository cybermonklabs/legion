package docs

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// BenchmarkPublishCatchUp measures a committed write's publish (Ledger.publish, timed apart from
// the commit) on the real store, from a room at the version before the write's first (at-base) and
// from a room one row behind it (one-behind), each with the publish's catch-up
// (catchUpBeforePublish) and without it (skipPublishCatchUp). The row behind is a paragraph another
// process stores, and the write inserts after it, as
// TestAWriteFromARoomBehindTheHeadReachesItsBrowserAfterTheUpdateItWasBuiltOn's does, so a room
// that publishes it without the catch-up holds it pending. Each case serves its document from a
// service of its own, with alice's browser in the room, and brings the room back to the head after
// each publish, outside the timer. Each reports the publishes' percentiles in milliseconds, the
// store reads the publish's catch-up made per publish, and failed-rooms, the times the case's room
// failed, which no percentile shows.
func BenchmarkPublishCatchUp(b *testing.B) {
	for _, room := range []struct {
		name   string
		behind bool
	}{{"at-base", false}, {"one-behind", true}} {
		for _, mode := range []struct {
			name string
			skip bool
		}{{"catch-up", false}, {"no-catch-up", true}} {
			b.Run(room.name+"/"+mode.name, func(b *testing.B) {
				fixture := newPublishFixture(b, mode.skip)
				var wantReads, reads int64
				if room.behind && !mode.skip {
					wantReads = 1
				}
				latencies := make([]time.Duration, 0, b.N)
				b.ReportAllocs()
				b.ResetTimer()
				for iteration := range b.N {
					b.StopTimer()
					after := "Second."
					if room.behind {
						after = fixture.storeARowTheRoomLacks(b, iteration)
					} else if behind := rowsBehind(b, fixture.service, fixture.artifactID); behind != 0 {
						b.Fatalf("the room stands %d rows behind the head before publish %d, want 0", behind, iteration)
					}
					ledger := fixture.commitInsert(b, fmt.Sprintf("Agent's paragraph %03d.", iteration), after)
					before := fixture.reads.Load()
					b.StartTimer()
					start := time.Now()
					ledger.publish()
					latencies = append(latencies, time.Since(start))
					b.StopTimer()
					ledger.Discard()
					got := fixture.reads.Load() - before
					if got != wantReads {
						b.Fatalf("publish %d's catch-up read the store %d times, want %d", iteration, got, wantReads)
					}
					reads += got
					fixture.service.catchUps.catchUp(context.Background(), fixture.artifactID)
					b.StartTimer()
				}
				b.StopTimer()
				// The count is taken on the eviction a failure starts, on a goroutine of its own: once
				// a failed room's eviction is done, its failure is counted.
				_ = fixture.service.awaitRoomRecovery(context.Background(), fixture.artifactID)
				reportLatencyPercentiles(b, latencies)
				b.ReportMetric(float64(reads)/float64(b.N), "catch-up-reads/op")
				b.ReportMetric(float64(fixture.failures.Load()), "failed-rooms")
			})
		}
	}
}

// publishFixture is one case of BenchmarkPublishCatchUp: a document on a database of its own,
// served by a service whose room of it holds alice's browser.
type publishFixture struct {
	service    *Service
	artifactID string
	// reads counts the store reads the room's catch-ups make (catchUps.afterRead).
	reads atomic.Int64
	// failures counts the failures of the document's room from its load on (beforeFailedEviction).
	failures atomic.Int64
}

// newPublishFixture seeds the document newProcessPair seeds, loads its room and connects alice's
// browser, on a service whose publishes skip their catch-up where skip says.
func newPublishFixture(b *testing.B, skip bool) *publishFixture {
	b.Helper()
	database := storetest.Open(b)
	artifactID := createIssueDocument(b, database, 1, "# First")
	// The service's lines, written beside the result lines, would split them for benchstat.
	service, server := newTestServiceInstanceOnClock(b, database, slog.New(slog.DiscardHandler), nil)
	seedServiceText(b, service, artifactID, "First.\n\nSecond.\n")
	fixture := &publishFixture{service: service, artifactID: artifactID}
	service.skipPublishCatchUp = skip
	service.catchUps.afterRead = func(string) { fixture.reads.Add(1) }
	service.beforeFailedEviction = func(string) { fixture.failures.Add(1) }
	service.afterPublishRefused = func(string) { b.Errorf("the room refused a publish, so its time is no publish's") }
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		b.Fatalf("load the room: %v", err)
	}
	browser := connectPeer(b, server.URL, artifactID, "alice")
	if err := browser.AwaitText(b, peerMarkdown, storedMarkdown(b, database, artifactID)); err != nil {
		b.Fatalf("alice's browser never received the document: %v", err)
	}
	return fixture
}

// storeARowTheRoomLacks stores a paragraph a browser appends to what the room holds as another
// process's append, which the room takes in only through a catch-up, and answers the paragraph.
func (f *publishFixture) storeARowTheRoomLacks(b *testing.B, iteration int) string {
	b.Helper()
	paragraph := fmt.Sprintf("Bob's paragraph %03d.", iteration)
	room := f.service.srv.GetDoc(f.artifactID)
	if room == nil {
		b.Fatal("the room is not resident")
	}
	_, update, err := peerEditUpdate(room, appendBlocks(b, paragraph+"\n"))
	if err != nil {
		b.Fatalf("make %q: %v", paragraph, err)
	}
	if _, err := NewPgVersioned(f.service.store).AppendUpdate(context.Background(), f.artifactID, update); err != nil {
		b.Fatalf("store %q: %v", paragraph, err)
	}
	if behind := rowsBehind(b, f.service, f.artifactID); behind != 1 {
		b.Fatalf("the room stands %d rows behind the head after %q is stored, want 1", behind, paragraph)
	}
	return paragraph
}

// commitInsert commits an agent's insert of markdown after the paragraph after, in a transaction
// joined as joinedWrite's is, and answers the transaction's ledger with its publish still to run
// (Ledger.commit).
func (f *publishFixture) commitInsert(b *testing.B, markdown, after string) *Ledger {
	b.Helper()
	ctx := context.Background()
	tx, err := f.service.store.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the write's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := f.service.Join(ctx, tx)
	if _, err := f.service.ApplyOps(joined, f.artifactID, []model.EditOp{
		{Op: "insert", Markdown: markdown, After: after},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		ledger.Discard()
		b.Fatalf("an agent's insert of %q: %v", markdown, err)
	}
	if err := ledger.commit(ctx); err != nil {
		b.Fatalf("commit the insert of %q: %v", markdown, err)
	}
	return ledger
}
