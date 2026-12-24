//go:build natslive

package router_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// steppedRouter is a world of two partitions whose router the test steps itself (CopyStep,
// CommitStep), and whose partition 1 owner a runs, with a session of partition 1 whose first
// context is registered, every source routed and committed. Partition 0 has no owner, so no pass
// record is stored, and the stream holds no source the test did not store. Owner A renews and
// refreshes nothing within a test, so only a route stops it once another owner takes over.
type steppedRouter struct {
	w      *world
	r      *router.Router
	sid    string
	a      *router.Owner
	ownerA *running
	routed uint64
}

func startSteppedRouter(t *testing.T) *steppedRouter {
	t.Helper()
	w := startWorld(t, 2, fanouttest.Options{})
	cfg := w.config("owner-a")
	cfg.LivenessEvery, cfg.FenceRefreshEvery = time.Hour, time.Hour
	owners, ownerA := w.startOwners(t, 0, cfg, 1)
	conn, _ := w.rig.ConnectFanout(t, 2)
	r, err := router.ActivateRouter(testnats.Context(t), conn, w.config("router"))
	if err != nil {
		t.Fatalf("acquire the router: %v", err)
	}
	t.Cleanup(r.Close)
	s := &steppedRouter{w: w, r: r, sid: w.sessionIn(t, "ses_stepped", 1), a: owners[0], ownerA: ownerA}
	w.register(t, s.sid, ctxN(1))
	s.routeAll(t)
	w.awaitMarker(t, s.sid, ctxN(1))
	s.commit(t)
	return s
}

// routeAll has the router take a copy step for each source stored past the last it routed.
func (s *steppedRouter) routeAll(t *testing.T) {
	t.Helper()
	for {
		next, err := s.w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, ">", s.routed+1)
		if errors.Is(err, bus.ErrNoMessage) {
			return
		}
		if err != nil {
			t.Fatalf("read the source after %d: %v", s.routed, err)
		}
		if err := s.r.CopyStep(testnats.Context(t)); err != nil {
			t.Fatalf("the router's copy step of %d: %v", next.Sequence, err)
		}
		s.routed = next.Sequence
	}
}

func (s *steppedRouter) commit(t *testing.T) {
	t.Helper()
	if err := s.r.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("the router's commit step: %v", err)
	}
}

// requireQuiet fails the test where the stream holds a source past the last the router routed
// other than a version of a copy fence, which an owner's takeover stores there and which concerns
// no partition.
func (s *steppedRouter) requireQuiet(t *testing.T) {
	t.Helper()
	for _, msg := range s.w.messagesOn(t, bus.Stream, ">") {
		if msg.Sequence > s.routed && msg.Subject != native.CopyFenceSubject(1) {
			t.Fatalf("the stream holds a source on %s at %d past the last the router routed, %d", msg.Subject, msg.Sequence, s.routed)
		}
	}
}

// directDecided is each decision of the session's direct mail the owner took, in order.
func directDecided(got *decisions) []scan.Decision {
	got.mu.Lock()
	defer got.mu.Unlock()
	var out []scan.Decision
	for _, d := range got.all {
		if d.Family == "direct" {
			out = append(out, d)
		}
	}
	return out
}

// requireDecided fails the test unless the owner decided each source of want once, copied, in
// that order, and no other source of the session's direct mail.
func requireDecided(t *testing.T, what string, got *decisions, want ...uint64) {
	t.Helper()
	var seqs []uint64
	for _, d := range directDecided(got) {
		if d.Decision != scan.DecisionCopied {
			t.Fatalf("%s: the owner decided the source at %d %s, want copied", what, d.Seq, d.Decision)
		}
		seqs = append(seqs, d.Seq)
	}
	if !slices.Equal(seqs, want) {
		t.Fatalf("%s: the owner decided the direct mail %v, want %v", what, seqs, want)
	}
}

// A partition's owner that resumes from its checkpoint below a source the router routed, and the
// owner before it confirmed, takes that source at the router's next commit step with no later
// source to route: it answers that it is behind, and the router routes it again each source since
// its checkpoint before it asks for the checkpoint again. Router.Run takes the commit step once
// each checkpoint interval, so on a quiet stream the new owner's copy lands within one. Owner A
// copies direct mail m and crashes before a commit passes m; owner B takes partition 1 over from
// the checkpoint below m. One commit step has B decide m and commit its checkpoint past it, and
// the mailbox holds m's one copy.
func TestARestartedOwnerTakesARoutedSourceAgainAtTheRoutersNextCommitStep(t *testing.T) {
	s := startSteppedRouter(t)
	m := s.w.directMail(t, s.sid)
	s.routeAll(t)
	s.w.awaitCopies(t, "once owner A copied m", s.sid, ctxN(1), m)
	if got := s.w.checkpointOf(t, 1); got >= m {
		t.Fatalf("partition 1's checkpoint is at %d before any commit step passed m at %d", got, m)
	}
	s.ownerA.crash(t)

	var decided decisions
	cfg := s.w.config("owner-b")
	cfg.OnDecided = decided.take
	s.w.startOwners(t, 1, cfg, 1)
	requireDecided(t, "before the commit step", &decided)
	s.requireQuiet(t)
	s.commit(t)
	requireDecided(t, "after one commit step", &decided, m)
	if got := s.w.checkpointOf(t, 1); got < m {
		t.Fatalf("partition 1's checkpoint is at %d after the commit step, want it at or past m at %d", got, m)
	}
	s.w.requireCopies(t, "after the commit step", s.sid, ctxN(1), m)
}

// A takeover while the deposed owner still runs leaves both owners subscribed to the partition's
// routes, and the new owner behind the router's position. Each route reaches both, and the router
// acts on the first reply: the deposed owner confirms the copy step of a source it decided, its
// copy refused under the new owner's mailbox fence and left unsettled, where the new owner answers
// that it is behind, so the router may move on before the new owner has the source. That costs at
// most a later reroute: the router's next route or commit step names the last source routed to or
// confirmed for the partition, which the new owner answers behind again, and the router routes it
// again each source since its checkpoint, so none is skipped. Owner A copies direct mail m1; owner
// B takes partition 1 over from the checkpoint below m1 while A runs; the router routes direct
// mail m2 and takes a commit step. B decides m1 and then m2, once each, the mailbox holds m1 and
// m2 once each, in order, and partition 1's checkpoint passes m2.
func TestATakeoverWhileTheDeposedOwnerRunsRoutesTheNewOwnerEverySourceOnceInOrder(t *testing.T) {
	s := startSteppedRouter(t)
	m1 := s.w.directMail(t, s.sid)
	s.routeAll(t)
	s.w.awaitCopies(t, "once owner A copied m1", s.sid, ctxN(1), m1)

	var decided decisions
	conn, proxy := s.w.rig.ConnectFanout(t, 0)
	cfg := s.w.pinnedThrough(t, proxy, s.w.config("owner-b"))
	cfg.OnDecided = decided.take
	ctx := testnats.Context(t)
	acq, err := router.ContendOwner(ctx, conn, cfg, 1)
	if err != nil {
		t.Fatalf("owner B's contention for partition 1: %v", err)
	}
	t.Cleanup(acq.Close)
	for _, step := range []func(context.Context) error{acq.TakeOwnerKey, acq.InstallCopyFence, acq.InstallMailboxFence, acq.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("owner B's takeover of partition 1: %v", err)
		}
	}
	b, err := acq.Activate(ctx)
	if err != nil {
		t.Fatalf("owner B's activation: %v", err)
	}
	t.Cleanup(b.Close)
	for done := false; !done; {
		if done, err = b.RebuildStep(ctx); err != nil && !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("owner B's rebuild: %v", err)
		}
	}
	if err := b.Start(ctx); err != nil {
		t.Fatalf("owner B's start: %v", err)
	}
	start(t, "owner B", conn, b.Drain, b.Run)
	if s.a.Err() != nil {
		t.Fatalf("owner A stopped before the router's next route: %v", s.a.Err())
	}

	m2 := s.w.directMail(t, s.sid)
	s.routeAll(t)
	s.commit(t)
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "owner B to decide m1 and m2", func() bool {
		return len(directDecided(&decided)) >= 2
	})
	requireDecided(t, "once the router routed m2 and took a commit step", &decided, m1, m2)
	s.w.awaitCopies(t, "once the router routed m2 and took a commit step", s.sid, ctxN(1), m1, m2)
	if got := s.w.checkpointOf(t, 1); got < m2 {
		t.Fatalf("partition 1's checkpoint is at %d after the commit step, want it at or past m2 at %d", got, m2)
	}
}
