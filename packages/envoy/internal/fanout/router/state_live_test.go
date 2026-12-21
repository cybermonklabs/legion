//go:build natslive

package router_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRouterRecoveryReadsOnlyItsPrivateCheckpointedView(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	cfg := w.config("replica-a")
	ownerConn, ownerProxy := w.rig.ConnectFanout(t, 0)
	o, err := router.ActivateOwner(testnats.Context(t), ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Close)
	start(t, "the partition owner", ownerConn, o.Drain, o.Run)
	routerConn, _ := w.rig.ConnectFanout(t, 1)
	a, err := router.ActivateRouter(testnats.Context(t), routerConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	sid := w.sessionIn(t, "ses_private_view", 0)
	w.register(t, sid, ctxN(1), alpha)
	source := w.topic(t, alpha)
	for len(w.copiedSources(t, sid, ctxN(1))) == 0 {
		if err := a.CopyStep(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.CommitStep(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	a.Close()
	view := fanouttest.StateSubject(store.RoutingPrefix + sid + "." + contextOf(t, sid, ctxN(1)))
	if got := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, view); len(got.Data) == 0 {
		t.Fatal("router committed no private view")
	}
	conn, proxy := w.rig.ConnectFanout(t, 2)
	// These gates make a partition-context read observable without permitting it.
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), "$KV.envoy_fanout.context.")
	chunk := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, "$KV.envoy_fanout.context.")
	cfg.Holder = "replica-b"
	b, err := router.ActivateRouter(testnats.Context(t), conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	select {
	case <-index.Held():
		t.Fatal("router listed partition contexts")
	default:
	}
	select {
	case <-chunk.Held():
		t.Fatal("router loaded partition contexts")
	default:
	}
	next := w.topic(t, alpha)
	for !slices.Contains(w.copiedSources(t, sid, ctxN(1)), next) {
		if err := b.CopyStep(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.CommitStep(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the owner to checkpoint while router uses its private view", func() (uint64, bool) {
		seq := w.checkpointOf(t, 0)
		return seq, seq >= source
	})
}
