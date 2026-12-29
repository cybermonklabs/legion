package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	notReady := KnownSessionTouches{Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	known := openKnownOn(t, conn, clock.Now, WithKnownSessionTouches(notReady), WithKnownSessionTimers(timers), WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
	return knownLossRig{hold: hold, conn: conn, known: known, clock: clock, timers: timers, logs: logs}
}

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

func (r knownLossRig) due() int {
	r.known.mu.RLock()
	defer r.known.mu.RUnlock()
	return len(r.known.markers.Due(r.clock.Now()))
}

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
	held := r.hold.Hold("$KV." + bus.KnownSessionBucket + "." + kvchunk.Prefix)
	r.timers.Advance(knownSessionSweepInterval)
	testwait.Receive(t, "the hold to withhold the reply to the pass's first chunk delete", held.Withheld())
	r.hold.Cut()
	r.timers.AwaitArmedAt(t, "the sweep's hourly tick after the pass whose chunk delete the drop lost, armed once that pass returned", first.Add(knownSessionSweepInterval))
	r.requireLine(t, "the known-session store could not collect the chunks no record names", "chunks_collected=0")

	r.restore(t)
	r.timers.Advance(knownSessionSweepInterval)
	r.timers.AwaitArmedAt(t, "the sweep's hourly tick after the next pass, armed once that pass returned", first.Add(2*knownSessionSweepInterval))
	if left := kvchunktest.LiveChunkKeys(t, rawKnown(t, r.conn)); len(left) != 0 {
		t.Fatalf("after the next pass the bucket holds the chunks %v of %v, want none: the next pass collects what the lost one did not. The log is:\n%s", left, orphans, r.logs.String())
	}
}

func TestAChunkMarkerPurgeLostWithItsConnectionKeepsItsMarkersForTheNextPass(t *testing.T) {
	t.Parallel()
	r := newKnownLossRig(t)
	const sessionID = "ses_known_purge_lost"
	if err := register(t, r.known, KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("first", 400)}); err != nil {
		t.Fatalf("record the first record: %v", err)
	}
	first, _ := r.known.cached(sessionID)
	replaced := first.stored().Chunks
	if replaced == 0 {
		t.Fatal("the first record was stored with no chunk, so its rewrite replaced none")
	}
	if err := r.known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("second", 400)}, nil); err != nil {
		t.Fatalf("record the second record: %v", err)
	}
	testwait.Until(t, "the store to be delivered the marker of every replaced chunk", func() (int, bool) {
		due := r.due()
		return due, due == replaced
	})
	r.clock.set(r.clock.Now().Add(kvchunk.MarkerGrace + time.Second))
	row, _ := r.known.cached(sessionID)
	live := row.stored().Chunks

	tick := r.timers.Now().Add(kvchunk.MarkerGrace)
	r.timers.AwaitArmedAt(t, "the sweep's marker tick", tick)
	ctx := testwait.Context(t)
	held := r.hold.Hold("$JS.API.STREAM.PURGE.KV_" + bus.KnownSessionBucket)
	passed := make(chan error, 1)
	go func() {
		_, err := r.known.purgeChunkMarkers(ctx)
		passed <- err
	}()
	testwait.Receive(t, "the hold to withhold the reply to the pass's purge", held.Withheld())
	r.hold.Cut()
	if err := testwait.Receive(t, "the pass whose purge the drop lost to answer while every reconnect is refused", passed); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the pass whose purge the drop lost answered %v, want bus.ErrRequestLostWithConnection", err)
	}
	r.requireLine(t, "the known-session store could not purge the markers of its replaced chunks",
		"markers_purged=0", fmt.Sprintf("markers_due=%d", replaced))
	if kept := r.due(); kept != replaced {
		t.Fatalf("after the pass whose purge the drop lost the store keeps %d markers, want the %d it did not purge, for the next pass", kept, replaced)
	}

	r.restore(t)
	r.timers.Advance(kvchunk.MarkerGrace)
	r.timers.AwaitArmedAt(t, "the sweep's marker tick after the next pass, armed once that pass returned", tick.Add(kvchunk.MarkerGrace))
	if subjects, kept := chunkSubjects(t, r.conn), r.due(); subjects != live || kept != 0 {
		t.Fatalf("after the next marker pass the bucket holds %d chunk subjects and the store keeps %d markers, want the record's %d live chunks and none", subjects, kept, live)
	}
}
