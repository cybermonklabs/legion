//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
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

// awaitRenewal waits until partition 0's liveness key, read at its stream's leader, holds a renewal
// stored since the call, and answers when that renewal was stored: a hold that starts then has the
// whole of the liveness bucket's age before the key ages out.
func (w *world) awaitRenewal(t *testing.T) time.Time {
	t.Helper()
	since := time.Now()
	return testwait.Until(t, "a renewal of partition 0's liveness", func() (time.Time, bool) {
		renewed := fanouttest.LastRenewal(t, w.ops, 0)
		return renewed, renewed.After(since)
	})
}

// awaitKept waits until partition 0's liveness key, read at its stream's leader, holds a renewal of
// p's owner at its term stored after released, the release of a hold, and fails the test at once
// where the owner stopped. The owner renews nothing under a hold and renews by compare-and-set on
// its last renewal, which a key that aged out under the hold refuses, and the owner stops then
// (store.ErrLivenessLost): so its first renewal after the release shows that the key kept its
// renewal across the hold.
func (w *world) awaitKept(t *testing.T, p *scan.Partition, what string, released time.Time) {
	t.Helper()
	testwait.Until(t, "the owner's renewal after the hold of "+what, func() (string, bool) {
		if err := p.Err(); err != nil {
			t.Fatalf("the owner stopped after the hold of %s: %v", what, err)
		}
		msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(store.LivenessKey(0)))
		if err != nil {
			return fmt.Sprintf("a read at the leader that failed: %v", err), false
		}
		renewal, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
		reading := fmt.Sprintf("%+v (%v) stored at %d at %s", renewal, err, msg.Sequence, msg.Time.Format(time.RFC3339Nano))
		return reading, err == nil && renewal.Holder == "replica-a" && renewal.Term == p.Term() && msg.Time.After(released)
	})
}

// Starting from every store in the Notifications account, each of the containment cut's moves runs
// while the owner's connection is held: ENVOY_MAILBOXES, envoy_fanout, its liveness bucket,
// envoy_presence, envoy_session_positions and envoy_transfers each move into their own account by
// snapshot and restore, keeping envoy_stream_id and the sequences. Each move has a hold of its own,
// which starts just after a renewal of the owner's liveness key (awaitRenewal) and holds only the
// store's move: the owner renews nothing under a hold, and a hold past the liveness bucket's age
// would lose it the partition. Once the hold is released the owner renews its key at its term
// (awaitKept), which shows that the key kept its renewal across the hold, and only then does the
// moved stream's leader move to a replica that did not restore it (fanouttest.Rig.MoveLeaders),
// with the owner connected: a leader change keeps the stream's Created and identity. The liveness
// bucket's stream keeps its leader: a leader change of it is no part of a move, and with no
// contender here an election that outlasts the bucket's age would depose the owner. The owner's
// connection buffers nothing while it reconnects, as a replica's storage connection, and the owner
// runs partition 0's authority pass before it takes its first source and not again within the
// test, so no hold cuts a write of a pass. The owner takes no move for a restore: after the holds'
// releases it rebuilds no copy and writes no rebuild_complete or stream_replaced marker, writes no
// witness record over the context's head key, names ENVOY_MAILBOXES' identity unchanged on every
// copy, keeps its checkpoint's identities and both reader positions, and stores every eligible copy
// once, in order; it counts the handled position written before the moves once and the one written
// after them once.
func TestTheContainmentCutsMovesAreNoRestore(t *testing.T) {
	w := startWorldOf(t, 1, fanouttest.Options{}, fanouttest.BeforeTheCut(), fanouttest.ContextHeads)
	sid := w.sessionIn(t, "ses_moved", 0)
	w.register(t, sid, ctxN(1), alpha)
	cfg := w.config("replica-a")
	var logs logtest.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the owner's log:\n%s", logs.String())
		}
	})
	// A write of a pass that a hold cuts goes unanswered, which stops the owner
	// (store.ErrUnanswered), and only a takeover, which no arm here makes, would resume the
	// partition. The owner runs its first pass before its run takes a source, and its next an hour
	// later, so none runs under a hold.
	cfg.Authority.PassEvery = time.Hour
	// The connection buffers nothing while it reconnects, as a replica's storage connection
	// (bus.Dial): a pull nats.go buffered during a hold would reach the server at the release as a
	// request no reader waits on, and take the first write after it from a reader durable, which
	// takes no acknowledgement.
	conn, proxy := w.rig.ConnectFanout(t, 0, func(o *natsgo.Options) error {
		o.AllowReconnect, o.MaxReconnect, o.ReconnectWait = true, -1, 10*time.Millisecond
		return nil
	}, natsgo.ReconnectBufSize(-1))
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		p.Close()
	})
	w.awaitMarker(t, sid, ctxN(1))
	s1, s2 := w.topic(t, alpha), w.topic(t, alpha)
	w.awaitCopies(t, "the sources before the move", sid, ctxN(1), s1, s2)
	presence := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
	position := w.positionWriter(t, sid, ctxN(1)).Write(t, handled(w.notifications, 1))
	testwait.Until(t, "the owner's checkpoint to name both readers past the writes before the move", func() (uint64, bool) {
		c := w.fullCheckpoint(t, 0)
		return c.SourceSeq, c.SourceSeq >= s2 && c.PresenceSeq != nil && *c.PresenceSeq >= presence && c.PositionsSeq != nil && *c.PositionsSeq >= position
	})
	before := w.fullCheckpoint(t, 0)
	head := w.headRevision(t, sid, ctxN(1))

	placement := fanouttest.BeforeTheCut()
	for _, stream := range fanouttest.CutMoves {
		placement = maps.Clone(placement)
		delete(placement, stream)
		renewed := w.awaitRenewal(t)
		cut := time.Now()
		proxy.Cut()
		testwait.Until(t, "the owner's connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
		dropped := time.Now()
		w.ops = w.rig.Move(t, w.ops, placement, 1, stream)
		reconnects := conn.Stats().Reconnects
		proxy.Restore()
		released := time.Now()
		t.Logf("%s: the hold started %v after the owner's last renewal; under it the connection dropped in %v and the store's move took %v; it was released %v after the owner's last renewal",
			stream, cut.Sub(renewed), dropped.Sub(cut), released.Sub(dropped), released.Sub(renewed))
		testwait.Until(t, "the owner's connection to come back", func() (uint64, bool) {
			return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
		})
		w.awaitKept(t, p, stream, released)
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
		c := w.fullCheckpoint(t, 0)
		return fmt.Sprintf("%+v", c), c.SourceSeq >= s4 && c.PresenceSeq != nil && *c.PresenceSeq >= presence && c.PositionsSeq != nil && *c.PositionsSeq >= position
	})
	if err := p.Err(); err != nil {
		t.Fatalf("the owner stopped: %v", err)
	}
	after := w.fullCheckpoint(t, 0)
	if after.SourceStreamID != before.SourceStreamID || after.MailboxStreamID != before.MailboxStreamID ||
		after.PresenceStreamID != before.PresenceStreamID || after.PositionsStreamID != before.PositionsStreamID {
		t.Errorf("the checkpoint after the move names the identities %s, %s, %s and %s; want those before it, %s, %s, %s and %s",
			after.SourceStreamID, after.MailboxStreamID, after.PresenceStreamID, after.PositionsStreamID,
			before.SourceStreamID, before.MailboxStreamID, before.PresenceStreamID, before.PositionsStreamID)
	}
	if after.RecoveryID != before.RecoveryID {
		t.Errorf("the checkpoint after the move names the restore %q, want %q as before it", after.RecoveryID, before.RecoveryID)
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
	if got := p.Counts().Receipts; got != 2 {
		t.Errorf("the owner counted %d receipts, want 2: one for the handled position before the move and one for the one after it", got)
	}
	if requests := w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)); len(requests) > 0 {
		t.Errorf("the owner requested %d retirements across the move, want none", len(requests))
	}
}
