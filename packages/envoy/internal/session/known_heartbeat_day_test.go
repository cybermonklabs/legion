package session

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heartbeatDay records a session of the 1.2 MB shape on a server of the default 1 MiB max
// payload, then rewrites it as a day of heartbeats does: 144 times, each KnownSessionRefreshAge
// after the last on the store's record clock. Its fake timer clock never moves, so no background
// pass runs, whatever the wall time. With purge, the test runs the marker pass kvchunk.MarkerGrace
// after each rewrite, once the watcher has delivered the deletes of the chunks it replaced. It
// reports how many chunks the record is stored in and how many chunk subjects the bucket holds
// after the day, and requires after each pass that the bucket hold the live chunks alone. The
// connection is a held bus client's (bustest.HeldClient), so the deadlines the bus arms itself for
// a bucket call run on a clock held until the test's give-up, and a fixture's (bustest.Fixture), so
// the store creates its bucket, since no listener creates one.
func heartbeatDay(t *testing.T, purge bool) (int, int) {
	t.Helper()
	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := bustest.Fixture(bustest.HeldClient(t, uri).Connection())
	clock := &knownClock{at: time.Now()}
	// The store's lines go to a buffer, not the test's log, so a day of 145 writes does not bury
	// the run; a failure prints them, since the store says there what it could not do. For a store
	// whose bucket did not open, requireKnownBucket prints the store's WARN, or all of the buffer when
	// no line carries that WARN's text, so the buffer is printed here for every other failure, one at
	// the open's cache wait included.
	logs := &logtest.Buffer{}
	bucketWarned := false
	t.Cleanup(func() {
		if t.Failed() && !bucketWarned {
			t.Logf("the store's log:\n%s", logs.String())
		}
	})
	known := openKnownOn(t, conn, clock.Now, WithKnownSessionTimers(clocktest.New(clock.Now())),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	bucketWarned = known.watch() == nil
	requireKnownBucket(t, known, logs)
	topics := []string{"notifications.dispatch.issue.K-0.>"}
	for i := range 300 {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.K-0.t%04d-%s", i, strings.Repeat("x", 3900)))
	}
	record := KnownSession{SessionID: "ses_known_day", Topics: topics}
	// Each write and marker pass runs under the test's own deadline, and each wait for the watcher
	// ends there too (testwait.Until): the day is 145 writes of 1.2 MB, and a request whose context
	// names no deadline ends at a fixed wait of five or ten seconds on the wall clock (nats.go's, the
	// bus's or the store's), which a loaded machine can outlast with nothing wrong.
	ctx := testwait.Context(t)
	if err := known.RecordWithin(ctx, record); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	row, ok := known.cached("ses_known_day")
	if !ok || !row.stored().Chunked() {
		t.Fatalf("the record of %d bytes of topics is not stored in chunks: %+v", len(strings.Join(topics, "")), row.stored())
	}
	chunks := row.stored().Chunks
	for beat := range 144 {
		clock.set(clock.Now().Add(KnownSessionRefreshAge))
		if err := known.RecordWithin(ctx, record); err != nil {
			t.Fatalf("heartbeat %d: %v", beat, err)
		}
		// The markers due count every chunk the rewrites so far replaced, less those a marker pass
		// purged and so forgot: the watcher has delivered this rewrite's deletes once they count
		// this rewrite's chunks too.
		want := chunks
		if !purge {
			want = chunks * (beat + 1)
		}
		testwait.Until(t, "the watcher to deliver the deletes of the replaced chunks", func() (int, bool) {
			known.mu.RLock()
			defer known.mu.RUnlock()
			due := len(known.markers.Due(clock.Now()))
			return due, due >= want
		})
		if !purge {
			continue
		}
		clock.set(clock.Now().Add(kvchunk.MarkerGrace))
		purged, err := known.purgeChunkMarkers(ctx)
		if err != nil || purged < chunks {
			t.Fatalf("heartbeat %d: the marker pass purged %d markers (%v), want the %d chunks the rewrite replaced", beat, purged, err, chunks)
		}
		if subjects := chunkSubjects(t, conn); subjects != chunks {
			t.Fatalf("heartbeat %d: after the marker pass the bucket holds %d chunk subjects, want the record's %d live chunks", beat, subjects, chunks)
		}
	}
	requireKnownTopics(t, "the store after a heartbeat day", known, "ses_known_day", topics)
	// The watcher delivers the last rewrite's deletes a moment after its write, and the loop above
	// waited for them: judge the fence now they are in.
	testwait.Until(t, fmt.Sprintf("the chunk copy's fence to hold the record's %d live chunks alone after 144 heartbeats: a replaced chunk's key must leave the fence with its delete", chunks), func() (int, bool) {
		known.mu.RLock()
		defer known.mu.RUnlock()
		fenced := known.chunks.Fenced()
		return fenced, fenced == chunks
	})
	return chunks, chunkSubjects(t, conn)
}

// The case: with the marker pass on, a day of heartbeats of a record of about 1.2 MB leaves the
// bucket holding the record's two live chunks and no marker, where the pass runs.
func TestAHeartbeatDayOfAChunkedKnownSessionRecordLeavesOnlyItsLiveChunks(t *testing.T) {
	t.Parallel()
	chunks, subjects := heartbeatDay(t, true)
	t.Logf("after 144 heartbeats with the marker pass: %d chunk subjects, the record in %d chunks", subjects, chunks)
	if chunks != 2 || subjects != chunks {
		t.Fatalf("after a heartbeat day the bucket holds %d chunk subjects for a record in %d chunks, want 2 and 2", subjects, chunks)
	}
}

// The control: the same day with no marker pass leaves every replaced chunk's marker, one subject
// each, which the bucket would keep for its 30-day MaxAge.
func TestAHeartbeatDayOfAChunkedKnownSessionRecordWithNoMarkerPassLeavesEveryMarker(t *testing.T) {
	t.Parallel()
	chunks, subjects := heartbeatDay(t, false)
	t.Logf("after 144 heartbeats with no marker pass: %d chunk subjects, the record in %d chunks", subjects, chunks)
	if want := chunks * 145; subjects != want {
		t.Fatalf("after a heartbeat day with no marker pass the bucket holds %d chunk subjects, want %d: %d live and %d markers", subjects, want, chunks, chunks*144)
	}
}
