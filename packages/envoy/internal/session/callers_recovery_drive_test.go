package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// knownLossRig is the known-session store on a NATS server of a small max payload, which its
// client reaches through a hold (testnats.ReplyHold), so a row can lose the reply of one of the
// sweep's bucket calls with its connection. Its record clock is one the row sets, and its timer
// clock a fake the row moves, so each of the sweep's passes runs at the row's move.
type knownLossRig struct {
	hold   *testnats.ReplyHold
	conn   *nats.Conn
	known  *KnownSessions
	clock  *knownClock
	timers *clocktest.Fake
	logs   *logtest.Buffer
}

func newKnownLossRig(t *testing.T) knownLossRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, kvchunktest.SmallPayloadURL(t))
	t.Cleanup(hold.Restore)
	conn := bustest.Fixture(bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond)).Connection())
	clock := &knownClock{at: time.Now()}
	timers := clocktest.New(clock.Now())
	logs := &logtest.Buffer{}
	known, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), WithKnownSessionClock(clock.Now),
		WithKnownSessionTimers(timers), WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		WithKnownSessionOpenWait(testwait.UntilGiveUp(t)), WithKnownSessionServeWait(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	requireKnownBucket(t, known, logs)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the known-session cache did not become ready: %v", err)
	}
	return knownLossRig{hold: hold, conn: conn, known: known, clock: clock, timers: timers, logs: logs}
}

// cutAt holds the replies to the requests on prefix, moves the timer clock by d, which fires the
// pass under test, waits until the hold has withheld the reply of the pass's request, and cuts the
// connection, refusing every reconnect until restore.
func (r knownLossRig) cutAt(t *testing.T, prefix string, d time.Duration) {
	t.Helper()
	held := r.hold.Hold(prefix)
	r.timers.Advance(d)
	testwait.Receive(t, "the hold to withhold the reply to the pass's request on "+prefix, held.Withheld())
	r.hold.Cut()
}

// restore ends the cut and waits for the client to reconnect and the store's cache to follow its
// bucket.
func (r knownLossRig) restore(t *testing.T) {
	t.Helper()
	r.hold.Restore()
	testwait.Until(t, "the store's client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	testwait.Until(t, "the store's cache to follow its bucket", func() (bool, bool) {
		following := r.known.watch().Following()
		return following, following
	})
}

// requireLine fails the test unless the store logged exactly one line saying msg, at WARN, holding
// each of wants and the loss of a request with its connection.
func (r knownLossRig) requireLine(t *testing.T, msg string, wants ...string) {
	t.Helper()
	lines := slices.Collect(strings.Lines(r.logs.Lines(fmt.Sprintf("msg=%q", msg))))
	if len(lines) != 1 {
		t.Fatalf("the store logged %d lines saying %q, want one; the log is:\n%s", len(lines), msg, r.logs.String())
	}
	for _, want := range append([]string{"level=WARN", bus.ErrRequestLostWithConnection.Error()}, wants...) {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("the store logged %s, want it to hold %q", lines[0], want)
		}
	}
}

// due is how many chunk markers the store holds for a purge as of its record clock.
func (r knownLossRig) due() int {
	r.known.mu.RLock()
	defer r.known.mu.RUnlock()
	return len(r.known.markers.Due(r.clock.Now()))
}

// A pass of the sweep whose delete of a chunk no record names lost its reply with its connection
// answers the loss in its WARN, naming no chunk collected, and returns; the sweep's next hourly
// tick, which it arms once a pass has returned whatever the pass answered (sweepUntilStopped), runs
// the next pass, whose collection deletes every such chunk (pass, collectChunks). The chunks are a
// record's with no manifest, as a write that stopped between its chunks and its manifest leaves
// them; the record clock is set past their grace, and the hold withholds the reply to the pass's
// first chunk delete, then cuts the connection and refuses every reconnect until that pass has
// returned.
//
// The control is pass with no WARN for a collection that failed: the row fails at its check of
// that line.
func TestAKnownSessionChunkCollectionLostWithItsConnectionIsMadeAgainByTheNextPass(t *testing.T) {
	t.Parallel()
	r := newKnownLossRig(t)
	const sessionID = "ses_known_orphaned_chunks"
	record, err := json.Marshal(KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("orphaned", 400), LastSeen: r.clock.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	written, err := kvchunk.Write(testwait.Context(t), r.known.watch().KV(), sessionID, record, nil, kvchunk.Layout{}, func(context.Context, bus.KeyValue, []byte) (uint64, error) {
		return 0, nil
	}, r.clock.Now, r.known.logger(), knownRecord, nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("write the chunks of a record with no manifest: %+v, %v", written, err)
	}
	orphans := slices.Sorted(slices.Values(written.Layout.Keys()))
	testwait.Until(t, "the store's chunk copy to take every chunk the write left", func() ([]string, bool) {
		r.known.mu.RLock()
		defer r.known.mu.RUnlock()
		taken := r.known.chunks.Unnamed(func(string) bool { return false }, r.clock.Now().Add(time.Second))
		return taken, slices.Equal(taken, orphans)
	})
	r.clock.set(r.clock.Now().Add(kvchunk.Grace + time.Minute))

	first := r.timers.Now().Add(knownSessionSweepInterval)
	r.timers.AwaitArmedAt(t, "the sweep's hourly tick", first)
	r.cutAt(t, "$KV."+bus.KnownSessionBucket+"."+kvchunk.Prefix, knownSessionSweepInterval)
	r.timers.AwaitArmedAt(t, "the sweep's hourly tick after the pass whose chunk delete the drop lost, armed once that pass returned", first.Add(knownSessionSweepInterval))
	r.requireLine(t, "the known-session store could not collect the chunks no record names", "chunks_collected=0")

	r.restore(t)
	r.timers.Advance(knownSessionSweepInterval)
	r.timers.AwaitArmedAt(t, "the sweep's hourly tick after the next pass, armed once that pass returned", first.Add(2*knownSessionSweepInterval))
	if left := kvchunktest.LiveChunkKeys(t, rawKnown(t, r.conn)); len(left) != 0 {
		t.Fatalf("after the next pass the bucket holds the chunks %v of %v, want none: the next pass collects what the lost one did not. The log is:\n%s", left, orphans, r.logs.String())
	}
}

// A marker pass whose purge of a replaced chunk's marker lost its reply with its connection answers
// the loss in its WARN, naming no marker purged, and keeps every marker it did not purge
// (purgeChunkMarkers); the sweep's next marker tick, which it arms once a pass has returned whatever
// the pass answered (sweepUntilStopped), runs the next pass, which purges each marker the lost pass
// kept. The markers are those a chunked record's rewrite left, delivered to the store and past
// kvchunk.MarkerGrace on its record clock; the hold withholds the reply to the pass's first purge,
// then cuts the connection and refuses every reconnect until that pass has returned.
//
// The control is purgeChunkMarkers forgetting every marker due, purged or not: the row fails at its
// count of the markers the lost pass kept.
func TestAChunkMarkerPurgeLostWithItsConnectionKeepsItsMarkersForTheNextPass(t *testing.T) {
	t.Parallel()
	r := newKnownLossRig(t)
	const sessionID = "ses_known_purge_lost"
	replaced := 0
	for _, label := range []string{"first", "second"} {
		if err := r.known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics(label, 400)}, nil); err != nil {
			t.Fatalf("record the %s record: %v", label, err)
		}
		if label == "first" {
			row, _ := r.known.cached(sessionID)
			replaced = row.stored().Chunks
		}
	}
	if replaced == 0 {
		t.Fatal("the first record was stored with no chunk, so its rewrite replaced none")
	}
	testwait.Until(t, "the store to be delivered the marker of every replaced chunk", func() (int, bool) {
		due := r.due()
		return due, due == replaced
	})
	r.clock.set(r.clock.Now().Add(kvchunk.MarkerGrace + time.Second))
	row, _ := r.known.cached(sessionID)
	live := row.stored().Chunks

	first := r.timers.Now().Add(kvchunk.MarkerGrace)
	r.timers.AwaitArmedAt(t, "the sweep's marker tick", first)
	r.cutAt(t, "$JS.API.STREAM.PURGE.KV_"+bus.KnownSessionBucket, kvchunk.MarkerGrace)
	r.timers.AwaitArmedAt(t, "the sweep's marker tick after the pass whose purge the drop lost, armed once that pass returned", first.Add(kvchunk.MarkerGrace))
	r.requireLine(t, "the known-session store could not purge the markers of its replaced chunks",
		"markers_purged=0", fmt.Sprintf("markers_due=%d", replaced))
	if kept := r.due(); kept != replaced {
		t.Fatalf("after the pass whose purge the drop lost the store keeps %d markers, want the %d it did not purge, for the next pass", kept, replaced)
	}

	r.restore(t)
	r.timers.Advance(kvchunk.MarkerGrace)
	r.timers.AwaitArmedAt(t, "the sweep's marker tick after the next pass, armed once that pass returned", first.Add(2*kvchunk.MarkerGrace))
	if subjects, kept := chunkSubjects(t, r.conn), r.due(); subjects != live || kept != 0 {
		t.Fatalf("after the next marker pass the bucket holds %d chunk subjects and the store keeps %d markers, want the record's %d live chunks and none", subjects, kept, live)
	}
}
