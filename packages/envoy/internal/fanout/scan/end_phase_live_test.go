//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	mailboxRecovery       = "mailbox-predecessor-restore"
	notificationsRecovery = "restore-notifications-1"
)

// TestAHeldSessionTakesAFreeSessionsEndPhaseAcrossRestoresOfTwoStreams uses a mailbox snapshot
// and restore, so its stores must preserve the restored messages and duplicate window.
func TestAHeldSessionTakesAFreeSessionsEndPhaseAcrossRestoresOfTwoStreams(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	held, free := w.sessionIn(t, "ses_held_end", 0), w.sessionIn(t, "ses_free_end", 0)
	w.register(t, held, ctxN(1), alpha)
	registered := w.register(t, free, ctxN(1), alpha)
	a, aConn, proxy := w.mailboxOwner(t, 0, "replica-a", 0, nil)
	copyMailboxThrough(t, a, registered)
	first := w.topic(t, alpha)
	copyMailboxThrough(t, a, first)
	second := w.topic(t, alpha)
	a.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)), protocol.Position{StreamID: w.notifications, Seq: second}, time.Now())
	copyMailboxThrough(t, a, second)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	third := w.topic(t, alpha)
	copyMailboxThrough(t, a, third)
	w.requireCopies(t, "before the restores", held, ctxN(1), first)
	w.requireCopies(t, "before the restores", free, ctxN(1), first, second, third)

	term, reconnects := a.Term(), aConn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "A's storage connection to drop", func() (bool, bool) { return aConn.IsConnected(), !aConn.IsConnected() })
	fanouttest.RestoreMailbox(t, w.ops, snap, "mailboxes-restored")
	restoredThrough := w.lastSeq(t, native.MailboxStream)
	fanouttest.ReidentifyNotifications(t, w.ops, "notifications-restored", notificationsRecovery)
	fanouttest.RequireRenewal(t, w.ops, 0, "replica-a", term)
	proxy.Restore()
	testwait.Until(t, "A's storage connection to reconnect", func() (uint64, bool) {
		return aConn.Stats().Reconnects, aConn.IsConnected() && aConn.Stats().Reconnects > reconnects
	})
	rebuildInPlace(t, a)
	fourth := w.topic(t, alpha)
	copyMailboxThrough(t, a, fourth)
	w.requireCopies(t, "while the session is held", held, ctxN(1), first)
	if st := w.contextState(t, held, ctxN(1)); st.RebuildEndSeq == nil || len(st.RebuildEndRecoveryIDs) != 2 {
		t.Fatalf("the held context's state owes the end phase %v %q, want the boundary and both restores' recovery ids", st.RebuildEndSeq, st.RebuildEndRecoveryIDs)
	}
	if err := a.Drain(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	aConn.Close()

	b, _, _ := w.mailboxOwner(t, 1, "replica-b", 0, nil)
	turnUntil(t, b, "the held session's copies through fourth", func() ([]uint64, bool) {
		got := w.copiedSources(t, held, ctxN(1))
		return got, slices.Equal(got, []uint64{first, second, third, fourth})
	})
	ids := []string{mailboxRecovery, notificationsRecovery}
	freeLog := w.endLog(t, free, restoredThrough, ids)
	completes := []string{
		native.MarkerRebuildComplete + " " + notificationsRecovery,
		native.MarkerRebuildComplete + " " + mailboxRecovery,
	}
	tail := append(append([]string{native.MarkerRegistration}, completes...), copyLine(fourth))
	if want := append([]string{copyLine(third)}, tail...); !slices.Equal(freeLog, want) {
		t.Fatalf("the free session's mailbox holds %q above restored_through %d, want %q", freeLog, restoredThrough, want)
	}
	if got, want := w.endLog(t, held, restoredThrough, ids), append([]string{copyLine(second), copyLine(third)}, tail...); !slices.Equal(got, want) {
		t.Fatalf("the held session's mailbox holds %q above restored_through %d, want %q, the free session's end phase in its order", got, restoredThrough, want)
	}
	turnUntil(t, b, "the held context's owed end phase to be cleared", func() (*uint64, bool) {
		st := w.contextState(t, held, ctxN(1))
		return st.RebuildEndSeq, st.RebuildEndSeq == nil && st.RebuildEndStreamID == "" && len(st.RebuildEndRecoveryIDs) == 0
	})
}

func rebuildInPlace(t *testing.T, owner *scan.Partition) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 60*time.Second)
	defer cancel()
	if began, err := owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the recovery in place: began %t, %v", began, err)
	}
	for done := false; !done; {
		var err error
		done, err = owner.RebuildStep(ctx)
		switch {
		case errors.Is(err, store.ErrUndecided):
			if err := clock.Real().Sleep(ctx, 100*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		case err != nil:
			t.Fatal(err)
		}
	}
}

func turnUntil[T any](t *testing.T, owner *scan.Partition, what string, holds func() (T, bool)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 90*time.Second)
	defer cancel()
	for {
		got, ok := holds()
		if ok {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("%s: still %v", what, got)
		}
		attempt, end := context.WithTimeout(ctx, 3*time.Second)
		err := owner.Turn(attempt)
		end()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: the owner's turn: %v", what, err)
		}
		if err := owner.CommitStep(ctx); err != nil && ctx.Err() == nil {
			t.Fatalf("%s: the owner's commit step: %v", what, err)
		}
		_ = clock.Real().Sleep(ctx, 100*time.Millisecond)
	}
}

func (w *world) lastSeq(t *testing.T, stream string) uint64 {
	t.Helper()
	status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatalf("read %s at its leader: %v", stream, err)
	}
	return status.LastSequence
}

func (w *world) endLog(t *testing.T, sid string, after uint64, recoveryIDs []string) []string {
	t.Helper()
	mailbox := mailboxOf(t, sid, ctxN(1))
	var out []string
	for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailbox)) {
		if msg.Sequence <= after {
			continue
		}
		header := natsgo.Header(msg.Header)
		switch marker := header.Get(native.HeaderMarker); marker {
		case "":
			out = append(out, "copy "+header.Get(native.HeaderSourceSeq))
		case native.MarkerGap:
		case native.MarkerRebuildComplete:
			entry := marker + " ?"
			for _, id := range recoveryIDs {
				want, err := native.FanoutMarkerID(native.FanoutMarker{Kind: native.MarkerRebuildComplete, MailboxSubject: mailbox, RecoveryID: id})
				if err != nil {
					t.Fatal(err)
				}
				if header.Get(jetstream.MsgIDHeader) == native.FanoutMsgIDPrefix+want {
					entry = marker + " " + id
				}
			}
			out = append(out, entry)
		default:
			out = append(out, marker)
		}
	}
	return out
}

func copyLine(seq uint64) string { return fmt.Sprintf("copy %d", seq) }
