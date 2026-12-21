//go:build natslive

package router_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func reconnecting() []natsgo.Option {
	return []natsgo.Option{func(o *natsgo.Options) error { o.AllowReconnect = true; return nil }, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10 * time.Millisecond)}
}

func reconnect(t *testing.T, conn *natsgo.Conn, proxy *testnats.Proxy) {
	t.Helper()
	before := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the storage connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
	proxy.Restore()
	testwait.Until(t, "the storage connection to reconnect", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > before
	})
}

// The router and an owner retain their terms across a notifications restore whose snapshot keeps
// their fences. Their writer holds make both read the recovery chain before routing or copying
// again; the router maps its checkpoint and routing positions, and new sources at reused sequences
// are routed under the new identity instead of refused by the recovered owner. The router drops
// the delivery of s4, which it routed and had not committed before the restore: held as the
// replaced stream's it would keep every later delivery unacknowledged, so the recreated durable's
// acknowledgement floor reaches the restored stream's last source once the router commits it.
func TestALiveRouterRoutesUnderTheRestoredNotificationsIdentity(t *testing.T) {
	w := startWorld(t, 2, fanouttest.Options{})
	ctx, cancel := context.WithTimeout(testnats.Context(t), 45*time.Second)
	defer cancel()
	cfg := w.config("replica-a")
	ownerConn, ownerProxy := w.rig.ConnectFanout(t, 0, reconnecting()...)
	o, err := router.ActivateOwner(ctx, ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Close)
	routerConn, routerProxy := w.rig.ConnectFanout(t, 1, reconnecting()...)
	r, err := router.ActivateRouter(ctx, routerConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	start(t, "the live partition owner", ownerConn, o.Drain, o.Run)
	sid := w.sessionIn(t, "ses_restore", 1)
	w.register(t, sid, ctxN(1), alpha)
	mailbox := mailboxOf(t, sid, ctxN(1))
	copyThrough := func(want int) {
		t.Helper()
		for len(w.copiedSources(t, sid, ctxN(1))) < want {
			if err := r.CopyStep(ctx); err != nil {
				t.Fatalf("route the next source: %v", err)
			}
		}
		if err := r.CommitStep(ctx); err != nil {
			t.Fatalf("commit routed sources: %v", err)
		}
	}
	s1 := w.topic(t, alpha)
	copyThrough(1)
	snap, err := testnats.SnapshotStream(ctx, w.ops.Conn(bus.Stream), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	s2 := w.topic(t, alpha)
	s3 := w.topic(t, alpha)
	copyThrough(3)
	w.topic(t, alpha)
	for len(w.copiedSources(t, sid, ctxN(1))) < 4 {
		if err := r.CopyStep(ctx); err != nil {
			t.Fatalf("route the source the router does not commit: %v", err)
		}
	}
	if err := w.ops.JetStream(bus.Stream).DeleteStream(ctx, bus.Stream); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, w.ops.Conn(bus.Stream), bus.Stream, snap); err != nil {
		t.Fatal(err)
	}
	legacy, err := w.ops.Conn(bus.Stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, legacy, bus.Stream, 3)
	if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(ctx, bus.Stream, router.ConsumerConfig()); err != nil {
		t.Fatalf("recreate the durable omitted by the snapshot: %v", err)
	}
	stream, err := w.ops.JetStream(bus.Stream).Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info := stream.CachedInfo()
	const identity = "notifications-restored"
	record, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "restore-notifications-1", PreviousStreamID: w.notifications, StreamID: identity, RestoredThrough: info.State.LastSeq})
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.Metadata[bus.StreamIDMetadataKey] = identity
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(record)
	if _, err := w.ops.JetStream(config.Name).UpdateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	reconnect(t, routerConn, routerProxy)
	reconnect(t, ownerConn, ownerProxy)
	n1 := w.topic(t, alpha)
	n2 := w.topic(t, alpha)
	if n1 != s2 || n2 != s3 {
		t.Fatalf("restore reused %d and %d, want %d and %d after %d", n1, n2, s2, s3, s1)
	}
	copyThrough(6)
	for _, seq := range []uint64{n1, n2} {
		found := false
		for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox) {
			h := natsgo.Header(msg.Header)
			if h.Get(native.HeaderMarker) == "" && h.Get(native.HeaderSourceStreamID) == identity && h.Get(native.HeaderSourceSeq) == native.FormatSequence(seq) {
				found = true
			}
		}
		if !found {
			t.Fatalf("no copy under the restored identity at %d", seq)
		}
	}
	msg, err := w.ops.Leader("KV_envoy_fanout").LastBySubject(ctx, "KV_envoy_fanout", "$KV.envoy_fanout."+store.CheckpointKey(store.RouterSlot))
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil || checkpoint.SourceStreamID != identity || checkpoint.SourceSeq != n2 {
		t.Fatalf("router checkpoint %+v, %v; want %s:%d", checkpoint, err, identity, n2)
	}
	durable, err := w.ops.JetStream(bus.Stream).Consumer(ctx, bus.Stream, router.Durable())
	if err != nil {
		t.Fatalf("open the recreated durable: %v", err)
	}
	testwait.Until(t, "the recreated durable's acknowledgement floor to reach the restored stream's last source", func() (uint64, bool) {
		info, err := durable.Info(testnats.Context(t))
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream == n2
	})
}

// A restore of envoy_fanout to a snapshot from before the router's activation takes the router's
// owner key back, so the router stops at its next step after its writer hold, routing nothing
// more, as a partition's owner stops at such a restore (store.Owner.HoldsOwnerKey).
func TestARouterStopsAtARestoreThatTakesItsOwnerKeyBack(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	ctx, cancel := context.WithTimeout(testnats.Context(t), 45*time.Second)
	defer cancel()
	cfg := w.config("replica-a")
	ownerConn, ownerProxy := w.rig.ConnectFanout(t, 0)
	o, err := router.ActivateOwner(ctx, ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Close)
	start(t, "the live partition owner", ownerConn, o.Drain, o.Run)
	sid := w.sessionIn(t, "ses_owner_key", 0)
	w.register(t, sid, ctxN(1), alpha)
	state := "KV_" + topology.FanoutStateBucket
	snap, err := testnats.SnapshotStream(ctx, w.ops.Conn(state), state)
	if err != nil {
		t.Fatal(err)
	}

	routerConn, routerProxy := w.rig.ConnectFanout(t, 0, reconnecting()...)
	r, err := router.ActivateRouter(ctx, routerConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	s1 := w.topic(t, alpha)
	for len(w.copiedSources(t, sid, ctxN(1))) < 1 {
		if err := r.CopyStep(ctx); err != nil {
			t.Fatalf("route %d: %v", s1, err)
		}
	}
	if err := r.CommitStep(ctx); err != nil {
		t.Fatalf("commit %d: %v", s1, err)
	}

	if err := w.ops.JetStream(state).DeleteStream(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(ctx, w.ops.Conn(state), state, snap); err != nil {
		t.Fatal(err)
	}
	js, err := w.ops.Conn(state).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.AwaitStreamCopies(t, js, state, 3)
	s2 := w.topic(t, alpha)
	routes := r.Counts().Routes
	reconnect(t, routerConn, routerProxy)
	if err := r.CopyStep(ctx); !errors.Is(err, store.ErrRestored) {
		t.Fatalf("the router's step after a restore took its owner key back: %v, want its stop for the restore", err)
	}
	if got := r.Counts().Routes; got != routes {
		t.Fatalf("the router sent %d more routes after a restore took its owner key back, want none: %d is not routed", got-routes, s2)
	}
}
