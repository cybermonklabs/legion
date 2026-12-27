//go:build natslive

package router_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type mailboxRouter struct {
	world      *world
	owner      *router.Owner
	router     *router.Router
	run        *running
	conn       *natsgo.Conn
	routerConn *natsgo.Conn
	proxy      *testnats.Proxy
	checkpoint uint64
}

// Partition 1 needs no authority writer; stepping the router separately leaves no checkpoint batch
// in flight when a test drains an owner or holds its connection for a restore.
func (w *world) mailboxRouter(t *testing.T, member int, holder string, ttl time.Duration, now clock.Clock) *mailboxRouter {
	t.Helper()
	cfg := w.config(holder)
	cfg.TTL, cfg.Clock = ttl, now
	cfg.CheckpointEvery, cfg.FenceRefreshEvery = time.Second, time.Hour
	conn, proxy := w.rig.ConnectFanout(t, member, reconnecting()...)
	proxy.SetLatency(90 * time.Millisecond)
	owner, err := activateOwner(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 1)
	if err != nil {
		t.Fatal(err)
	}
	run := start(t, holder+"'s mailbox owner", conn, owner.Drain, owner.Run)
	routerConn, routeProxy := w.rig.ConnectFanout(t, (member+1)%3)
	routeProxy.SetLatency(90 * time.Millisecond)
	r, err := activateRouter(testnats.Context(t), routerConn, cfg)
	if err != nil {
		owner.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		owner.Close()
		run.crash(t)
		r.Close()
		routerConn.Close()
	})
	return &mailboxRouter{world: w, owner: owner, router: r, run: run, conn: conn, routerConn: routerConn, proxy: proxy}
}

func (r *mailboxRouter) through(ctx context.Context, source uint64) error {
	for r.checkpoint < source {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.router.CopyStep(ctx); err != nil {
			return err
		}
		if err := r.router.CommitStep(ctx); err != nil {
			return err
		}
		msg, err := r.world.ops.Leader(fanouttest.StateStream).LastBySubject(ctx, fanouttest.StateStream, fanouttest.StateSubject(listenerwire.CheckpointKey(listenerwire.RouterSlot)))
		if err != nil {
			return err
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			return err
		}
		r.checkpoint = checkpoint.SourceSeq
	}
	return nil
}

func (r *mailboxRouter) copyThrough(t *testing.T, source uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if err := r.through(ctx, source); err != nil {
		t.Fatalf("route and commit through %d: %v", source, err)
	}
}

func (r *mailboxRouter) drain(t *testing.T) {
	t.Helper()
	if err := r.router.Drain(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.owner.Close()
	r.run.drained(t)
	r.routerConn.Close()
}

// A routed owner's mailbox chain survives a takeover and a restore of ENVOY_MAILBOXES in place. It
// keeps its stores on disk: its claim rests on a snapshot and restore.
func TestTheRouterMailboxChainSurvivesTakeoverAndInPlaceRestore(t *testing.T) {
	// The in-place claim rests on the restore finishing before B's liveness key ages out, so this
	// world uses an age that outlasts a slow file-store restore.
	w := startWorld(t, 2, fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot, LivenessAge: 35 * time.Second})
	sid := w.sessionIn(t, "ses_predecessor", 1)
	a := w.mailboxRouter(t, 0, "replica-a", 0, nil)
	a.copyThrough(t, w.register(t, sid, ctxN(1), alpha))
	first := w.directMail(t, sid)
	a.copyThrough(t, first)
	mailbox := mailboxOf(t, sid, ctxN(1))
	a.drain(t)
	b := w.mailboxRouter(t, 1, "replica-b", 0, nil)
	missing := b.proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.LastRead(mailbox), 1)
	lost := b.proxy.LoseAnswers(mailbox, native.HeaderPublicationDigest+": ", 1, 0)
	second := w.directMail(t, sid)
	b.copyThrough(t, second)
	fanouttest.RequireLost(t, "B's first copy acknowledgement", lost)
	fanouttest.RequireReplaced(t, "B's takeover mailbox read", missing)
	before := w.messagesOn(t, native.MailboxStream, mailbox)
	fanouttest.RequireMailboxPredecessors(t, before)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	third := w.directMail(t, sid)
	b.copyThrough(t, third)
	fourth := w.directMail(t, sid)
	b.copyThrough(t, fourth)
	discarded := w.messagesOn(t, native.MailboxStream, mailbox)
	oldTip := discarded[len(discarded)-1].Sequence
	if len(discarded) < len(before)+2 {
		t.Fatalf("the mailbox gained %d messages before restore, want at least two acknowledged tail copies", len(discarded)-len(before))
	}
	term := b.owner.Term()
	b.run.once.Do(func() { b.run.stop(t) })
	oldReconnects := b.conn.Stats().Reconnects
	b.proxy.Cut()
	testwait.Until(t, "B's storage connection to drop", func() (bool, bool) { return b.conn.IsConnected(), !b.conn.IsConnected() })
	const identity = "mailbox-predecessor-restored"
	fanouttest.RestoreMailbox(t, w.ops, snapshot, identity)
	fanouttest.RequireRenewal(t, w.ops, 1, "replica-b", term)
	b.proxy.Restore()
	testwait.Until(t, "B's storage connection to reconnect", func() (uint64, bool) {
		return b.conn.Stats().Reconnects, b.conn.IsConnected() && b.conn.Stats().Reconnects > oldReconnects
	})
	b.run = start(t, "B's restored mailbox owner", b.conn, b.owner.Drain, b.owner.Run)
	fifth := w.directMail(t, sid)
	b.copyThrough(t, fifth)
	if b.owner.Term() != term {
		t.Fatalf("the restore changed B's term from %d to %d, want in-place recovery", term, b.owner.Term())
	}
	fanouttest.RequireFirstRestoredMailboxWrite(t, w.ops, mailbox, identity, before, oldTip)
	fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailbox))
	w.requireCopies(t, "after the mailbox restore", sid, ctxN(1), first, second, third, fourth, fifth)
}

func TestTheRouterMailboxPassesAnExpiredDuplicateAfterTakeover(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_expired", 1)
	a := w.mailboxRouter(t, 0, "replica-a", 0, nil)
	a.copyThrough(t, w.register(t, sid, ctxN(1), alpha))
	a.drain(t)
	b := w.mailboxRouter(t, 1, "replica-b", time.Second, nil)
	fanouttest.RequireExpiredMailboxExit(t, w.ops, b.proxy, mailboxOf(t, sid, ctxN(1)), func() uint64 { return w.directMail(t, sid) }, b.through)
}

func TestTheRouterMailboxPassesAnExpiredReadBackAfterTakeover(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_expired_readback", 1)
	a := w.mailboxRouter(t, 0, "replica-a", 0, nil)
	a.copyThrough(t, w.register(t, sid, ctxN(1), alpha))
	a.drain(t)
	now := clocktest.Held()
	b := w.mailboxRouter(t, 1, "replica-b", 2*time.Second, clocktest.WithNow(clock.Real(), now.Now))
	if b.owner.Term() <= a.owner.Term() {
		t.Fatalf("B's term %d did not succeed A's term %d", b.owner.Term(), a.owner.Term())
	}
	fanouttest.RequireExpiredMailboxReadBackExit(t, w.ops, b.proxy, mailboxOf(t, sid, ctxN(1)), func() uint64 { return w.directMail(t, sid) }, b.through, now.Advance)
}
