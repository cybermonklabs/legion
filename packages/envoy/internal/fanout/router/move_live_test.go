//go:build natslive

package router_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// headRevision is the revision of the head key of sid's context named n, read at
// envoy_context_records' leader.
func (w *world) headRevision(t *testing.T, sid, n string) uint64 {
	t.Helper()
	subject, err := native.ContextHeadKeySubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	head, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read %s's head key at the leader: %v", sid, err)
	}
	return head.Sequence
}

// resumeWithin bounds each wait for the owner after the hold's release, well inside the test's own
// -timeout, so a fan-out that took the move for a restore fails with what it did instead.
const resumeWithin = 60 * time.Second

// awaitResumed waits up to resumeWithin until read holds, and fails the test at once when the
// mailbox of sid's context named n holds any marker besides the registration's, which only a
// fan-out that took the move for a restore writes, and with read's last value once the bound
// passes.
func (w *world) awaitResumed(t *testing.T, what, sid, n string, read func() (string, bool)) {
	t.Helper()
	end := time.Now().Add(resumeWithin)
	for {
		if got := w.markers(t, sid, n); len(got) != 1 || got[0] != native.MarkerRegistration {
			t.Fatalf("the mailbox holds the markers %v after the move, want the registration marker alone: the owner took the move for a restore", got)
		}
		last, ok := read()
		if ok {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the partition did not resume within %s of the hold's release: waiting for %s, last read %s", resumeWithin, what, last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// lastSeq is stream's last sequence, as the stream's operator reads it.
func (w *world) lastSeq(t *testing.T, stream string) uint64 {
	t.Helper()
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	return s.CachedInfo().State.LastSeq
}

// awaitRenewedAfter waits up to resumeWithin until arm runs the router and partition 0, and each
// one's liveness key holds a renewal at its term in terms stored above held, the liveness stream's
// last sequence while the hold kept every renewal out, and fails the test at once where a key holds
// a renewal above held at another term. An owner renews nothing under the hold and renews by
// compare-and-set on its last renewal, which a key that aged out under the hold refuses, and the
// owner stops then (store.ErrLivenessLost): so each one's first renewal after the release at its
// term shows that its key kept its renewal across the hold, and that neither stopped at a renewal
// its hold left behind.
func (w *world) awaitRenewedAfter(t *testing.T, arm *router.Arm, held uint64, terms map[uint32]uint64) {
	t.Helper()
	end := time.Now().Add(resumeWithin)
	for {
		owned := arm.Owned()
		reading := fmt.Sprintf("routing %t, partitions %v", arm.Routing(), owned)
		holds := arm.Routing() && slices.Equal(owned, []uint32{0})
		for _, slot := range []uint32{listenerwire.RouterSlot, 0} {
			renewed := false
			msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(slot)))
			if err == nil && msg.Sequence > held {
				renewal, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
				if err != nil || renewal.Holder != "replica-a" || renewal.Term != terms[slot] {
					t.Fatalf("after the hold %s holds %+v (%v) at %d, want replica-a's renewal at term %d: the key did not keep that owner's renewal across the hold", store.LivenessKey(slot), renewal, err, msg.Sequence, terms[slot])
				}
				renewed = true
			}
			reading += fmt.Sprintf(", %s renewed after the hold %t", store.LivenessKey(slot), renewed)
			holds = holds && renewed
		}
		if holds {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the arm did not hold the router and partition 0 again within %s of the hold's release: %s", resumeWithin, reading)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// renewalSpread is the most the test lets the router's and the partition owner's last liveness
// renewals lie apart when its hold starts, just after the newest of them, so the hold's release
// comes within the liveness bucket's age of the oldest. Two owners that renew each
// store.LivenessEvery always have a newest renewal within half of it, 1 s, of an oldest one
// (alignRenewals); the rest is room for a renewal a loaded machine makes late.
const renewalSpread = 3 * time.Second

// alignRenewals waits until each of slots' liveness key, read at its stream's leader, holds a
// renewal stored since the call, and answers the stored time of the oldest of those renewals once
// the newest lies within renewalSpread of it, just after the newest. While they lie further apart
// it waits for the oldest's owner to renew again, which makes it the newest. Each owner renews each
// store.LivenessEvery, so two owners' renewals alternate round the interval, and one of the two
// gaps between them spans at most half of it; the waits reach the renewal that ends that gap within
// one renewal of each owner.
func (w *world) alignRenewals(t *testing.T, slots []uint32) time.Time {
	t.Helper()
	after := map[uint32]time.Time{}
	for _, slot := range slots {
		after[slot] = time.Now()
	}
	for range slots {
		renewed := testwait.Until(t, "a renewal of each owner's liveness", func() (map[uint32]time.Time, bool) {
			stored := map[uint32]time.Time{}
			fresh := true
			for _, slot := range slots {
				stored[slot] = fanouttest.LastRenewal(t, w.ops, slot)
				fresh = fresh && stored[slot].After(after[slot])
			}
			return stored, fresh
		})
		oldest, newest := slots[0], slots[0]
		for _, slot := range slots {
			if renewed[slot].Before(renewed[oldest]) {
				oldest = slot
			}
			if renewed[slot].After(renewed[newest]) {
				newest = slot
			}
		}
		if spread := renewed[newest].Sub(renewed[oldest]); spread <= renewalSpread {
			t.Logf("the owners' last renewals lie %v apart, the oldest on the liveness key %s", spread, store.LivenessKey(oldest))
			return renewed[oldest]
		}
		after[oldest] = renewed[oldest]
	}
	t.Fatalf("the owners' last renewals never lay within %v of each other in %d renewals of each", renewalSpread, len(slots))
	return time.Time{}
}

// requireNoStopFor fails the test where logs report a stop of the router or an owner (a
// store.StopError) for any of causes.
func requireNoStopFor(t *testing.T, logs *logtest.Recorder, causes ...error) {
	t.Helper()
	for _, record := range logs.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			var stop *store.StopError
			if err, ok := attr.Value.Any().(error); ok && errors.As(err, &stop) && slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(stop.Cause, cause) }) {
				t.Errorf("%s: %v", record.Message, stop)
			}
			return true
		})
	}
}

// logRecords logs each record logs kept, as slog's text handler writes it, under what.
func logRecords(t *testing.T, what string, logs *logtest.Recorder) {
	t.Helper()
	var text strings.Builder
	handler := slog.NewTextHandler(&text, &slog.HandlerOptions{Level: slog.LevelDebug})
	for _, record := range logs.Records() {
		_ = handler.Handle(context.Background(), record)
	}
	t.Logf("%s:\n%s", what, text.String())
}

// pointed is the sequence seq points to, or none.
func pointed(seq *uint64) string {
	if seq == nil {
		return "none"
	}
	return strconv.FormatUint(*seq, 10)
}

// Starting from every store in the Notifications account, the containment cut's moves run while
// the connection of the arm that runs the router and the partition's owner is held:
// ENVOY_MAILBOXES, envoy_fanout, its liveness bucket, envoy_presence, envoy_session_positions and
// envoy_transfers each move into their own account by snapshot and restore, keeping
// envoy_stream_id and the sequences. Each move has a hold of its own, which starts just after a
// renewal of the router's liveness key and of the owner's, once the two lie within renewalSpread of
// each other (alignRenewals), and holds only that store's move and a read of the liveness stream's
// last sequence, so it is released within the liveness bucket's age of each one's last renewal: the
// arm renews nothing under a hold. A commit a hold cuts stops neither the router nor the owner. Once
// a hold is released the router and the owner the arm runs each renew their keys at their terms
// (awaitRenewedAfter), which shows that each key kept its renewal across the hold, and only then
// does the moved stream's leader move to a replica that did not restore it
// (fanouttest.Rig.MoveLeaders), with the arm connected: a leader change keeps a stream's Created and
// identity. The liveness bucket's stream keeps its leader: a leader change of it is no part of a
// move, and an election that outlasts the bucket's age would depose an owner. Neither takes a move
// for a restore: no stop names one, and after the holds' releases the owner rebuilds no copy and
// writes no rebuild_complete or stream_replaced marker,
// writes no witness record over the context's head key, names ENVOY_MAILBOXES' identity unchanged
// on every copy, keeps its checkpoint's identities and both reader positions, and stores every
// eligible copy once, in order; the router keeps its checkpoint's identity; the partition's owners
// count the handled position written before the move once and the one written after it once.
func TestTheContainmentCutsMovesAreNoRestore(t *testing.T) {
	w := startWorldOf(t, 1, fanouttest.Options{}, fanouttest.BeforeTheCut())
	sid := w.sessionIn(t, "ses_moved", 0)
	w.register(t, sid, ctxN(1), alpha)
	var logs logtest.Recorder
	t.Cleanup(func() {
		if t.Failed() {
			logRecords(t, "the arm's log", &logs)
		}
	})
	cfg := w.config("replica-a")
	cfg.Logger = slog.New(&logs)
	// The connection buffers nothing while it reconnects, as a replica's storage connection
	// (bus.Dial): a pull nats.go buffered during the hold would reach the server at the release as a
	// request no reader waits on, and take the first write after it from a reader durable, which
	// takes no acknowledgement.
	conn, proxy := w.rig.ConnectFanout(t, 0, append(reconnecting(), natsgo.ReconnectBufSize(-1))...)
	arm, _ := w.startArmOn(t, conn, proxy, cfg)
	w.awaitAll(t, arm, "the arm to run the router and partition 0")
	nudge := w.nudger()

	w.awaitMarker(t, sid, ctxN(1))
	s1, s2 := w.topic(t, alpha), w.topic(t, alpha)
	w.awaitCopies(t, "the sources before the move", sid, ctxN(1), s1, s2)
	presence := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	position := w.positionWriter(t, sid, ctxN(1)).Write(t, handled(w.notifications, 1))
	testwait.Until(t, "the owner's checkpoint to name both readers past the writes before the move", func() (uint64, bool) {
		nudge(t)
		c := w.fullCheckpoint(t, 0)
		return c.SourceSeq, c.SourceSeq >= s2 && c.PresenceSeq != nil && *c.PresenceSeq >= presence && c.PositionsSeq != nil && *c.PositionsSeq >= position
	})
	before, routerBefore := w.fullCheckpoint(t, 0), w.fullCheckpoint(t, listenerwire.RouterSlot)
	head := w.headRevision(t, sid, ctxN(1))
	slots := []uint32{listenerwire.RouterSlot, 0}
	terms := map[uint32]uint64{}
	for _, slot := range slots {
		terms[slot] = fanouttest.OwnerTerm(t, w.ops, slot)
	}
	placement := fanouttest.BeforeTheCut()
	for _, stream := range fanouttest.CutMoves {
		placement = maps.Clone(placement)
		delete(placement, stream)
		reconnects := conn.Stats().Reconnects
		oldest := w.alignRenewals(t, slots)
		cut := time.Now()
		proxy.Cut()
		testwait.Until(t, "the held connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
		dropped := time.Now()
		w.ops = w.rig.Move(t, w.ops, placement, 1, stream)
		held := w.lastSeq(t, fanouttest.LivenessStream)
		proxy.Restore()
		released := time.Now()
		t.Logf("%s: the hold started %v after the oldest of the owners' last renewals; under it the connection dropped in %v, and it was released %v after it started and %v after the oldest of the owners' last renewals",
			stream, cut.Sub(oldest), dropped.Sub(cut), released.Sub(cut), released.Sub(oldest))
		testwait.Until(t, "the held connection to come back", func() (uint64, bool) {
			return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
		})
		w.awaitRenewedAfter(t, arm, held, terms)
		if stream != fanouttest.LivenessStream {
			w.rig.MoveLeaders(t, w.ops, stream)
			t.Logf("%s: its leader moved %v after the release", stream, time.Since(released))
		}
	}

	s3, s4 := w.topic(t, alpha), w.topic(t, alpha)
	want := []uint64{s1, s2, s3, s4}
	w.awaitResumed(t, "the sources before and after the move, each once and in order", sid, ctxN(1), func() (string, bool) {
		got := w.copiedSources(t, sid, ctxN(1))
		return fmt.Sprint(got), slices.Equal(got, want)
	})
	presence = fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	position = w.positionWriter(t, sid, ctxN(1)).Write(t, handled(w.notifications, 2))
	w.awaitResumed(t, "the owner's checkpoint to name both readers past the writes after the move", sid, ctxN(1), func() (string, bool) {
		nudge(t)
		c := w.fullCheckpoint(t, 0)
		reading := fmt.Sprintf("source %d (want %d), presence %s (want %d), positions %s (want %d)", c.SourceSeq, s4, pointed(c.PresenceSeq), presence, pointed(c.PositionsSeq), position)
		return reading, c.SourceSeq >= s4 && c.PresenceSeq != nil && *c.PresenceSeq >= presence && c.PositionsSeq != nil && *c.PositionsSeq >= position
	})
	requireNoStopFor(t, &logs, store.ErrStateWriteRefused, store.ErrRestored)
	after, routerAfter := w.fullCheckpoint(t, 0), w.fullCheckpoint(t, listenerwire.RouterSlot)
	if after.SourceStreamID != before.SourceStreamID || after.MailboxStreamID != before.MailboxStreamID ||
		after.PresenceStreamID != before.PresenceStreamID || after.PositionsStreamID != before.PositionsStreamID {
		t.Errorf("the checkpoint after the move names the identities %s, %s, %s and %s; want those before it, %s, %s, %s and %s",
			after.SourceStreamID, after.MailboxStreamID, after.PresenceStreamID, after.PositionsStreamID,
			before.SourceStreamID, before.MailboxStreamID, before.PresenceStreamID, before.PositionsStreamID)
	}
	if after.RecoveryID != before.RecoveryID || routerAfter.RecoveryID != routerBefore.RecoveryID {
		t.Errorf("the checkpoints after the move name the restores %q and %q, want %q and %q as before it", after.RecoveryID, routerAfter.RecoveryID, before.RecoveryID, routerBefore.RecoveryID)
	}
	if routerAfter.SourceStreamID != routerBefore.SourceStreamID {
		t.Errorf("the router's checkpoint names %s after the move, want %s as before it", routerAfter.SourceStreamID, routerBefore.SourceStreamID)
	}
	if got := w.markers(t, sid, ctxN(1)); len(got) != 1 || got[0] != native.MarkerRegistration {
		t.Errorf("the mailbox holds the markers %v, want the registration marker alone", got)
	}
	w.requireCopies(t, "after the move", sid, ctxN(1), s1, s2, s3, s4)
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctxN(1))) {
		if got := natsgo.Header(msg.Header).Get(native.HeaderMailboxStreamID); got != before.MailboxStreamID {
			t.Errorf("the message at %d of the mailbox names %s's identity %q, want %q", msg.Sequence, native.MailboxStream, got, before.MailboxStreamID)
		}
	}
	if got := w.headRevision(t, sid, ctxN(1)); got != head {
		t.Errorf("the context's head key moved from revision %d to %d across the move: the owner wrote over it", head, got)
	}
	if got := arm.Counts().Receipts; got != 2 {
		t.Errorf("the partition's owners counted %d receipts, want 2: one for the handled position before the move and one for the one after it", got)
	}
	if requests := w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
		t.Errorf("the owner requested %d retirements across the move, want none", len(requests))
	}
}
