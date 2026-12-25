//go:build natslive

package router_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	index := proxy.Withhold(fanouttest.StreamInfo(fanouttest.StateStream), "$KV.envoy_fanout.context.")
	chunk := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, "$KV.envoy_fanout.context.")
	cfg.Holder = "replica-b"
	ctx, cancel := context.WithCancel(testnats.Context(t))
	type activation struct {
		router *router.Router
		err    error
	}
	activated := make(chan activation, 1)
	go func() {
		b, err := router.ActivateRouter(ctx, conn, cfg)
		activated <- activation{b, err}
	}()
	received := false
	t.Cleanup(func() {
		cancel()
		index.Release()
		chunk.Release()
		if !received {
			result := testwait.Receive(t, "the router's cancelled activation to end", activated)
			if result.router != nil {
				result.router.Close()
			}
		}
	})
	var result activation
	select {
	case <-index.Held():
		t.Fatal("router listed partition contexts")
	case <-chunk.Held():
		t.Fatal("router loaded partition contexts")
	case result = <-activated:
		received = true
	case <-ctx.Done():
		t.Fatalf("router activation did not end: %v", ctx.Err())
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	b := result.router
	t.Cleanup(b.Close)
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

// TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits writes a field this
// release does not know into the router's checkpoint and partition 0's between two replicas, as a
// later release that declares it would, and requires the next replica's commits of each to write
// it back unchanged (listenerwire.FanoutCheckpoint), so a rollback to this release keeps what the
// later one wrote.
func TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits(t *testing.T) {
	const name, value = "ends_frontier_at", `{"seq":7,"stream_id":"notifications-a"}`
	ctx := testnats.Context(t)
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unknown", 0)
	w.register(t, sid, ctxN(1), alpha)
	slots := []uint32{listenerwire.RouterSlot, 0}
	// commitThrough takes a's steps until source is copied and both checkpoints pass it, and
	// answers both checkpoints.
	commitThrough := func(what string, a *router.Router, source uint64) []listenerwire.FanoutCheckpoint {
		return testwait.Until(t, fmt.Sprintf("%s to pass the source at %d", what, source), func() ([]listenerwire.FanoutCheckpoint, bool) {
			if err := a.CopyStep(ctx); err != nil {
				t.Fatalf("%s: the router's copy step: %v", what, err)
			}
			if err := a.CommitStep(ctx); err != nil {
				t.Fatalf("%s: the router's commit step: %v", what, err)
			}
			var checkpoints []listenerwire.FanoutCheckpoint
			for _, slot := range slots {
				checkpoints = append(checkpoints, fanouttest.LeaderCheckpoint(t, w.ops, slot))
			}
			return checkpoints, checkpoints[0].SourceSeq >= source && checkpoints[1].SourceSeq >= source
		})
	}

	cfg := w.config("replica-a")
	ownerConn, ownerProxy := w.rig.ConnectFanout(t, 0)
	o, err := router.ActivateOwner(ctx, ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-a: %v", err)
	}
	t.Cleanup(o.Close)
	owner := start(t, "replica-a's owner of partition 0", ownerConn, o.Drain, o.Run)
	routerConn, _ := w.rig.ConnectFanout(t, 1)
	a, err := router.ActivateRouter(ctx, routerConn, cfg)
	if err != nil {
		t.Fatalf("activate the router as replica-a: %v", err)
	}
	commitThrough("replica-a's commits", a, w.topic(t, alpha))
	a.Close()
	owner.drained(t)
	for _, slot := range slots {
		fanouttest.AddUnknownCheckpointField(t, w.ops, slot, name, value)
	}

	cfg.Holder = "replica-b"
	ownerConn, ownerProxy = w.rig.ConnectFanout(t, 2)
	o, err = router.ActivateOwner(ctx, ownerConn, w.pinnedThrough(t, ownerProxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as replica-b: %v", err)
	}
	t.Cleanup(o.Close)
	start(t, "replica-b's owner of partition 0", ownerConn, o.Drain, o.Run)
	routerConn, _ = w.rig.ConnectFanout(t, 0)
	b, err := router.ActivateRouter(ctx, routerConn, cfg)
	if err != nil {
		t.Fatalf("activate the router as replica-b: %v", err)
	}
	t.Cleanup(b.Close)
	for commit := 1; commit <= 2; commit++ {
		checkpoints := commitThrough(fmt.Sprintf("replica-b's commit %d", commit), b, w.topic(t, alpha))
		for i, slot := range slots {
			if want := (listenerwire.FanoutUnknown{name: value}); !maps.Equal(checkpoints[i].Unknown, want) {
				t.Fatalf("replica-b's commit %d wrote the fields of %s this release does not know as %v, want %v kept unchanged",
					commit, listenerwire.CheckpointKey(slot), checkpoints[i].Unknown, want)
			}
		}
	}
}
