//go:build natslive

package router_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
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

// Starting from every store in the Notifications account, the containment cut's moves run while
// the router's and the owner's connections are held: ENVOY_MAILBOXES, envoy_fanout, its liveness
// bucket, envoy_presence, envoy_session_positions and envoy_transfers each move into their own
// account by snapshot and restore, keeping envoy_stream_id and the sequences, and each moved
// stream's leader moves to a replica that did not restore it. Neither takes a move for a restore:
// after the hold's release the owner rebuilds no copy and writes no rebuild_complete or
// stream_replaced marker, writes no witness record over the context's head key, names
// ENVOY_MAILBOXES' identity unchanged on every copy, keeps its checkpoint's identities and both
// reader positions, and stores every eligible copy once, in order; the router keeps its
// checkpoint's identity; the owner counts the handled position written before the move once and
// the one written after it once.
func TestTheContainmentCutsMovesAreNoRestore(t *testing.T) {
	w := startWorldOf(t, 1, fanouttest.Options{}, fanouttest.BeforeTheCut())
	sid := w.sessionIn(t, "ses_moved", 0)
	w.register(t, sid, ctxN(1), alpha)
	cfg := w.config("replica-a")
	routerConn, routerProxy := w.rig.ConnectFanout(t, 0, reconnecting()...)
	r, err := router.ActivateRouter(testnats.Context(t), routerConn, cfg)
	if err != nil {
		t.Fatalf("acquire the router: %v", err)
	}
	t.Cleanup(r.Close)
	start(t, "the router", routerConn, r.Drain, r.Run)
	ownerConn, ownerProxy := w.rig.ConnectFanout(t, 1, reconnecting()...)
	o, err := router.ActivateOwner(testnats.Context(t), ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	t.Cleanup(o.Close)
	start(t, "the owner", ownerConn, o.Drain, o.Run)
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

	held := []struct {
		conn  *natsgo.Conn
		proxy *testnats.Proxy
	}{{routerConn, routerProxy}, {ownerConn, ownerProxy}}
	reconnects := make([]uint64, len(held))
	for i, h := range held {
		h.proxy.Cut()
		testwait.Until(t, "a held connection to drop", func() (bool, bool) { return h.conn.IsConnected(), !h.conn.IsConnected() })
		reconnects[i] = h.conn.Stats().Reconnects
	}
	w.ops = w.rig.Move(t, w.ops, nil, 1, fanouttest.CutMoves...)
	for i, h := range held {
		h.proxy.Restore()
		testwait.Until(t, "a held connection to come back", func() (uint64, bool) {
			return h.conn.Stats().Reconnects, h.conn.IsConnected() && h.conn.Stats().Reconnects > reconnects[i]
		})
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
		return fmt.Sprintf("%+v", c), c.SourceSeq >= s4 && c.PresenceSeq != nil && *c.PresenceSeq >= presence && c.PositionsSeq != nil && *c.PositionsSeq >= position
	})
	if err := o.Err(); err != nil {
		t.Fatalf("the owner stopped: %v", err)
	}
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
	if got := o.Counts().Receipts; got != 2 {
		t.Errorf("the owner counted %d receipts, want 2: one for the handled position before the move and one for the one after it", got)
	}
	if requests := w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
		t.Errorf("the owner requested %d retirements across the move, want none", len(requests))
	}
}
