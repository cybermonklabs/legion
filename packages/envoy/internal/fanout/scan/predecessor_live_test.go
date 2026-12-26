//go:build natslive

package scan_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Driving source and commit steps separately leaves no state batch in flight at the writer hold.
func (w *world) mailboxOwner(t *testing.T, member int, holder string, ttl time.Duration, now clock.Clock, logger *slog.Logger) (*scan.Partition, *natsgo.Conn, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, member, func(o *natsgo.Options) error { o.AllowReconnect = true; return nil }, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
	proxy.SetLatency(90 * time.Millisecond)
	cfg := w.config(holder)
	cfg.TTL, cfg.Clock, cfg.Logger = ttl, now, logger
	cfg.CheckpointEvery = time.Second
	cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour
	owner, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	return owner, conn, proxy
}

// A lost publish acknowledgement ends one attempt, not the source's outer copy deadline.
func mailboxThrough(owner *scan.Partition) func(context.Context, uint64) error {
	return func(ctx context.Context, source uint64) error {
		for owner.Settled() < source {
			if err := ctx.Err(); err != nil {
				return err
			}
			attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
			var err error
			if owner.Seen() < source {
				err = owner.CopyStep(attempt)
			} else {
				err = owner.Turn(attempt)
			}
			cancel()
			if err != nil && (!errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil) {
				return err
			}
			if owner.Settled() < source {
				if err := clock.Real().Sleep(ctx, 100*time.Millisecond); err != nil {
					return err
				}
			}
		}
		return owner.CommitStep(ctx)
	}
}

func copyMailboxThrough(t *testing.T, owner *scan.Partition, source uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if err := mailboxThrough(owner)(ctx, source); err != nil {
		t.Fatalf("copy and commit through %d: %v", source, err)
	}
}

// A scan owner's mailbox chain survives a takeover and a restore of ENVOY_MAILBOXES in place. It
// keeps its stores on disk: its claim rests on a snapshot and restore.
func TestTheScanMailboxChainSurvivesTakeoverAndInPlaceRestore(t *testing.T) {
	w := startWorld(t, 1, snapshotWorld)
	sid := w.sessionIn(t, "ses_predecessor", 0)
	a, aConn, _ := w.mailboxOwner(t, 0, "replica-a", 0, nil, nil)
	copyMailboxThrough(t, a, w.register(t, sid, ctxN(1), alpha))
	first := w.directMail(t, sid)
	copyMailboxThrough(t, a, first)
	mailbox := mailboxOf(t, sid, ctxN(1))
	if err := a.Drain(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	aConn.Close()
	b, conn, proxy := w.mailboxOwner(t, 1, "replica-b", 0, nil, nil)
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.LastRead(mailbox), 1)
	lost := proxy.LoseAnswers(mailbox, native.HeaderPublicationDigest+": ", 1, 0)
	second := w.directMail(t, sid)
	copyMailboxThrough(t, b, second)
	fanouttest.RequireLost(t, "B's first copy acknowledgement", lost)
	fanouttest.RequireReplaced(t, "B's takeover mailbox read", missing)
	before := w.messagesOn(t, native.MailboxStream, mailbox)
	fanouttest.RequireMailboxPredecessors(t, before)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	third := w.directMail(t, sid)
	copyMailboxThrough(t, b, third)
	fourth := w.directMail(t, sid)
	copyMailboxThrough(t, b, fourth)
	discarded := w.messagesOn(t, native.MailboxStream, mailbox)
	oldTip := discarded[len(discarded)-1].Sequence
	if len(discarded) < len(before)+2 {
		t.Fatalf("the mailbox gained %d messages before restore, want at least two acknowledged tail copies", len(discarded)-len(before))
	}
	term := b.Term()
	oldReconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "B's storage connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
	const identity = "mailbox-predecessor-restored"
	fanouttest.RestoreMailbox(t, w.ops, snapshot, identity)
	fanouttest.RequireRenewal(t, w.ops, 0, "replica-b", term)
	proxy.Restore()
	testwait.Until(t, "B's storage connection to reconnect", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > oldReconnects
	})
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if began, err := b.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("B's recovery after the mailbox restore: began %t, %v", began, err)
	}
	for done := false; !done; {
		if err := ctx.Err(); err != nil {
			t.Fatal(err)
		}
		if done, err = b.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatal(err)
		}
	}
	fifth := w.directMail(t, sid)
	copyMailboxThrough(t, b, fifth)
	if b.Term() != term {
		t.Fatalf("the restore changed B's term from %d to %d, want in-place recovery", term, b.Term())
	}
	fanouttest.RequireFirstRestoredMailboxWrite(t, w.ops, mailbox, identity, before, oldTip)
	fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailbox))
	w.requireCopies(t, "after the mailbox restore", sid, ctxN(1), first, second, third, fourth, fifth)
}

func TestTheScanMailboxPassesAnExpiredDuplicateAfterTakeover(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_expired", 0)
	a, conn, _ := w.mailboxOwner(t, 0, "replica-a", 0, nil, nil)
	copyMailboxThrough(t, a, w.register(t, sid, ctxN(1), alpha))
	if err := a.Drain(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	b, _, proxy := w.mailboxOwner(t, 1, "replica-b", time.Second, nil, nil)
	fanouttest.RequireExpiredMailboxExit(t, w.ops, proxy, mailboxOf(t, sid, ctxN(1)), func() uint64 { return w.directMail(t, sid) }, mailboxThrough(b))
}

func TestTheScanMailboxPassesAnExpiredReadBackAfterTakeover(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_expired_readback", 0)
	a, conn, _ := w.mailboxOwner(t, 0, "replica-a", 0, nil, nil)
	copyMailboxThrough(t, a, w.register(t, sid, ctxN(1), alpha))
	if err := a.Drain(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	now := clocktest.Held()
	b, _, proxy := w.mailboxOwner(t, 1, "replica-b", 2*time.Second, clocktest.WithNow(clock.Real(), now.Now), nil)
	if b.Term() <= a.Term() {
		t.Fatalf("B's term %d did not succeed A's term %d", b.Term(), a.Term())
	}
	fanouttest.RequireExpiredMailboxReadBackExit(t, w.ops, proxy, mailboxOf(t, sid, ctxN(1)), func() uint64 { return w.directMail(t, sid) }, mailboxThrough(b), now.Advance)
}

func TestACheckpointedMidSourceTakeoverKeepsTheConfirmedRecipientPrefix(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	fanouttest.RequireStoresInMemory(t, w.rig)
	ctx := testnats.Context(t)
	first := w.sessionIn(t, "ses_cursor_a", 0)
	firstMailbox := mailboxOf(t, first, ctxN(1))
	firstHash := fmt.Sprintf("%x", sha256.Sum256([]byte(firstMailbox)))
	var second, secondMailbox string
	for i := range 256 {
		candidate := w.sessionIn(t, fmt.Sprintf("ses_cursor_z%03d", i), 0)
		mailbox := mailboxOf(t, candidate, ctxN(1))
		if hash := fmt.Sprintf("%x", sha256.Sum256([]byte(mailbox))); hash > firstHash {
			second, secondMailbox = candidate, mailbox
			break
		}
	}
	if second == "" {
		t.Fatal("no second recipient follows the first in both mailbox-hash and context-key order")
	}
	w.register(t, first, ctxN(1), alpha)
	lastRegistration := w.register(t, second, ctxN(1), alpha)
	activate := func(member int, holder string) (*scan.Partition, *natsgo.Conn, *testnats.Proxy) {
		t.Helper()
		conn, proxy := w.rig.ConnectFanout(t, member)
		cfg := w.config(holder)
		cfg.CheckpointEvery, cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour, time.Hour
		cfg.RecipientCursor = true
		owner, err := scan.Activate(ctx, conn, w.pinnedThrough(t, proxy, cfg), 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(owner.Close)
		return owner, conn, proxy
	}
	a, conn, proxy := activate(0, "cursor-a")
	copyMailboxThrough(t, a, lastRegistration)
	blocked := proxy.Withhold(secondMailbox, native.HeaderPublicationDigest+": ")
	defer blocked.Drop()
	source := w.topic(t, alpha)
	for a.Seen() < source {
		attempt, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		err := a.CopyStep(attempt)
		cancel()
		if err != nil && (!errors.Is(err, context.DeadlineExceeded) || a.Seen() < source) {
			t.Fatalf("copy through the interrupted source at %d: %v", source, err)
		}
	}
	select {
	case <-blocked.Held():
	default:
		t.Fatal("the source did not reach its second recipient")
	}
	w.requireCopies(t, "before the mid-source checkpoint", first, ctxN(1), source)
	w.requireCopies(t, "while the second recipient is blocked", second, ctxN(1))
	before := w.messagesOn(t, native.MailboxStream, firstMailbox)
	if err := a.CommitStep(ctx); err != nil {
		t.Fatal(err)
	}
	checkpoint := w.fullCheckpoint(t, 0)
	if checkpoint.SourceSeq >= source {
		t.Fatalf("the checkpoint passed the unfinished source: %+v", checkpoint)
	}
	if checkpoint.CursorStreamID != w.notifications || checkpoint.CursorSeq == nil || *checkpoint.CursorSeq != source ||
		checkpoint.CursorPhase != listenerwire.FanoutCursorPhaseCopy || checkpoint.CursorMailboxHash != firstHash {
		t.Errorf("the mid-source checkpoint lost the confirmed recipient: source %s:%d, phase copy, hash %s; got %+v",
			w.notifications, source, firstHash, checkpoint)
	}
	blocked.Drop()
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	b, _, _ := activate(1, "cursor-b")
	if b.Term() <= a.Term() {
		t.Fatalf("the successor's term %d did not pass %d", b.Term(), a.Term())
	}
	copyMailboxThrough(t, b, source)
	w.requireCopies(t, "after takeover", first, ctxN(1), source)
	w.requireCopies(t, "after takeover", second, ctxN(1), source)
	after := w.messagesOn(t, native.MailboxStream, firstMailbox)
	if len(after) != len(before) {
		t.Errorf("the successor revisited the committed recipient: its mailbox grew from %d messages to %d", len(before), len(after))
	}
	if checkpoint := w.fullCheckpoint(t, 0); checkpoint.SourceSeq < source {
		t.Fatalf("the successor did not settle the source at %d: %+v", source, checkpoint)
	}
}
