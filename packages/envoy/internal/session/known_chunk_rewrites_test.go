//go:build testhooks

package session

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rewriteRig is a known-session store on the small-payload server (kvchunktest.SmallPayloadNATS, a
// held bus client: each bucket call the bus bounds, and each write or read whose context names no
// deadline, waits until the test's give-up), and the session it recorded, whose topics are past the
// server's max payload, so the record is stored in chunks. The store's record clock moves only when
// the test moves it, and its timer clock never moves, so no background pass runs: the rows run the
// marker pass themselves, and every rewrite replaces the record's chunks and leaves their markers,
// as each heartbeat's rewrite does.
type rewriteRig struct {
	conn   *nats.Conn
	clock  *knownClock
	known  *KnownSessions
	record KnownSession
	chunks int
}

func newRewriteRig(t *testing.T) rewriteRig {
	t.Helper()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &knownClock{at: time.Now()}
	// The store's lines go to a buffer, not the test's log; a failure prints them, since the store
	// says there what it could not do. A store whose bucket did not open has had its WARN printed by
	// requireKnownBucket already.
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
	record := KnownSession{SessionID: "ses_known_rewritten", Topics: kvchunktest.Topics("rewritten", 400)}
	if err := known.RecordWithin(testwait.Context(t), record); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	row, ok := known.cached(record.SessionID)
	if !ok || !row.stored().Chunked() || row.stored().Chunks < 2 {
		t.Fatalf("the record of %d bytes of topics is not stored in chunks: %+v", len(strings.Join(record.Topics, "")), row.stored())
	}
	return rewriteRig{conn: conn, clock: clock, known: known, record: record, chunks: row.stored().Chunks}
}

// rewrite writes the record again KnownSessionRefreshAge after the last write on the record clock,
// as a heartbeat does, then waits for the watcher to deliver the deletes of the chunks the rewrite
// replaced, and requires exactly want markers due then. The markers due count every chunk the
// rewrites so far replaced, less those a marker pass purged and forgot, so this rewrite's deletes
// are in once the count reaches want; a count that stays at the earlier rewrites' chunks, or goes
// past want, fails the row.
func (r rewriteRig) rewrite(t *testing.T, n, want int) {
	t.Helper()
	r.clock.set(r.clock.Now().Add(KnownSessionRefreshAge))
	if err := r.known.RecordWithin(testwait.Context(t), r.record); err != nil {
		t.Fatalf("rewrite %d: %v", n, err)
	}
	due := testwait.Until(t, fmt.Sprintf("the watcher to deliver the deletes of the %d chunks rewrite %d replaced", r.chunks, n), func() (int, bool) {
		r.known.mu.RLock()
		defer r.known.mu.RUnlock()
		due := len(r.known.markers.Due(r.clock.Now()))
		return due, due >= want
	})
	if due != want {
		t.Fatalf("after rewrite %d the store holds %d markers due, want %d", n, due, want)
	}
}

// requireLiveChunksFenced requires the chunk copy's fence to hold the record's live chunks alone: a
// replaced chunk's key leaves the fence with its delete, which rewrite waited for.
func (r rewriteRig) requireLiveChunksFenced(t *testing.T, n int) {
	t.Helper()
	r.known.mu.RLock()
	fenced := r.known.chunks.Fenced()
	r.known.mu.RUnlock()
	if fenced != r.chunks {
		t.Fatalf("after rewrite %d the chunk copy's fence holds %d keys, want the record's %d live chunks", n, fenced, r.chunks)
	}
}

// With no marker pass, every rewrite leaves its replaced chunks' markers: after rewrite n the store
// counts n times the record's chunks as markers due, and the bucket holds one subject for each live
// chunk and each marker, which it would keep for its 30-day MaxAge.
func TestRewritesOfAChunkedKnownSessionRecordWithNoMarkerPassLeaveEveryMarker(t *testing.T) {
	t.Parallel()
	r := newRewriteRig(t)
	for n := 1; n <= 3; n++ {
		r.rewrite(t, n, r.chunks*n)
		if subjects := chunkSubjects(t, r.conn); subjects != r.chunks*(n+1) {
			t.Fatalf("after rewrite %d with no marker pass the bucket holds %d chunk subjects, want %d: %d live and %d markers", n, subjects, r.chunks*(n+1), r.chunks, r.chunks*n)
		}
		r.requireLiveChunksFenced(t, n)
	}
	requireKnownTopics(t, "the store after three rewrites", r.known, r.record.SessionID, r.record.Topics)
}

// With the marker pass, each rewrite's markers stay until kvchunk.MarkerGrace after their delivery
// and go then: a pass one second short of the grace purges nothing and leaves the live chunks and
// the markers, and a pass at the grace purges exactly the chunks the rewrite replaced and leaves the
// live chunks alone.
func TestRewritesOfAChunkedKnownSessionRecordWithTheMarkerPassLeaveOnlyItsLiveChunks(t *testing.T) {
	t.Parallel()
	r := newRewriteRig(t)
	ctx := testwait.Context(t)
	for n := 1; n <= 3; n++ {
		r.rewrite(t, n, r.chunks)
		delivered := r.clock.Now()
		r.clock.set(delivered.Add(kvchunk.MarkerGrace - time.Second))
		if purged, err := r.known.purgeChunkMarkers(ctx); err != nil || purged != 0 {
			t.Fatalf("rewrite %d: one second short of the grace the marker pass purged %d markers (%v), want none", n, purged, err)
		}
		if subjects := chunkSubjects(t, r.conn); subjects != 2*r.chunks {
			t.Fatalf("rewrite %d: before the grace the bucket holds %d chunk subjects, want %d live chunks and %d markers", n, subjects, r.chunks, r.chunks)
		}
		r.clock.set(delivered.Add(kvchunk.MarkerGrace))
		if purged, err := r.known.purgeChunkMarkers(ctx); err != nil || purged != r.chunks {
			t.Fatalf("rewrite %d: at the grace the marker pass purged %d markers (%v), want the %d chunks the rewrite replaced", n, purged, err, r.chunks)
		}
		if subjects := chunkSubjects(t, r.conn); subjects != r.chunks {
			t.Fatalf("rewrite %d: after the marker pass the bucket holds %d chunk subjects, want the record's %d live chunks", n, subjects, r.chunks)
		}
		r.requireLiveChunksFenced(t, n)
	}
	requireKnownTopics(t, "the store after three rewrites", r.known, r.record.SessionID, r.record.Topics)
}

// The one round trip at the real max payload: a record of about 1.2 MB, on a server of the default
// 1 MiB max payload, is stored in two chunks and answered whole, by the store that wrote it and by a
// store that reads the bucket afresh. The client is held (bustest.HeldClient), so its bucket calls
// and its writes wait until the test's give-up.
func TestAKnownSessionRecordOfAbout1Point2MBIsStoredInTwoChunksAndAnsweredWholeAtTheDefaultMaxPayload(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	conn := bustest.Fixture(bustest.HeldClient(t, uri).Connection())
	known := openKnownOn(t, conn, stillNow())
	topics := []string{"notifications.dispatch.issue.K-0.>"}
	for i := range 300 {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.K-0.t%04d-%s", i, strings.Repeat("x", 3900)))
	}
	const sessionID = "ses_known_large"
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: topics}); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	row, ok := known.cached(sessionID)
	if !ok || row.stored().Chunks != 2 {
		t.Fatalf("the record of %d bytes of topics is stored as %+v, want 2 chunks", len(strings.Join(topics, "")), row.stored())
	}
	requireKnownTopics(t, "the store that wrote it", known, sessionID, topics)
	requireKnownTopics(t, "a store that reads the bucket afresh", openKnownOn(t, conn, stillNow()), sessionID, topics)
	if subjects := chunkSubjects(t, conn); subjects != 2 {
		t.Fatalf("the bucket holds %d chunk subjects, want the record's 2 chunks", subjects)
	}
}
