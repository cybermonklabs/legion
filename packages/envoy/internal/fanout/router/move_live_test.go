//go:build natslive

package router_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
// one's liveness key holds a renewal stored above held, the liveness stream's last sequence while
// the hold kept every renewal out: the router and the owner the arm runs then hold their slots, and
// neither stops at a renewal its hold left behind.
func (w *world) awaitRenewedAfter(t *testing.T, arm *router.Arm, held uint64) {
	t.Helper()
	end := time.Now().Add(resumeWithin)
	for {
		owned := arm.Owned()
		reading := fmt.Sprintf("routing %t, partitions %v", arm.Routing(), owned)
		holds := arm.Routing() && slices.Equal(owned, []uint32{0})
		for _, slot := range []uint32{store.RouterSlot, 0} {
			msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(slot)))
			renewed := err == nil && msg.Sequence > held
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
// envoy_stream_id and the sequences, and each moved stream's leader moves to a replica that did not
// restore it. A commit the hold cuts stops neither the router nor the owner. A hold that outlasts
// the liveness key's age can stop either at its next renewal (store.ErrLivenessLost), and the arm
// then takes that slot again at a new term; so once the hold is released the test waits until the
// router and the owner the arm runs have each renewed their keys. Neither takes a move for a
// restore: no stop names one, and after the hold's release the owner rebuilds no copy and writes no
// rebuild_complete or stream_replaced marker, writes no witness record over the context's head
// key, names ENVOY_MAILBOXES' identity unchanged on every copy, keeps its checkpoint's identities
// and both reader positions, and stores every eligible copy once, in order; the router keeps its
// checkpoint's identity; the partition's owners count the handled position written before the move
// once and the one written after it once.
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
	before, routerBefore := w.fullCheckpoint(t, 0), w.fullCheckpoint(t, store.RouterSlot)
	head := w.headRevision(t, sid, ctxN(1))

	proxy.Cut()
	testwait.Until(t, "the held connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
	reconnects := conn.Stats().Reconnects
	w.ops = w.rig.Move(t, w.ops, nil, 1, fanouttest.CutMoves...)
	held := w.lastSeq(t, fanouttest.LivenessStream)
	proxy.Restore()
	testwait.Until(t, "the held connection to come back", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
	})
	w.awaitRenewedAfter(t, arm, held)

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
	after, routerAfter := w.fullCheckpoint(t, 0), w.fullCheckpoint(t, store.RouterSlot)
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
