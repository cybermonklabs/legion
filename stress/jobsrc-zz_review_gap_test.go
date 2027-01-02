package main

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type reviewGap struct {
	*blockedLanes
	cfg    listenerDeliveryHandlerConfig
	met    *metrics.Registry
	relay  *testnats.UnansweredRelay
	term   *keptSweepTerm
	block  bus.KeptGap
	inside string
	began  []string
}

func newReviewGap(t *testing.T) *reviewGap {
	t.Helper()
	b := newBlockedLanes(t, takesAll)
	g := &reviewGap{blockedLanes: b, cfg: b.cfg, met: metrics.New()}
	g.relay = testnats.StartUnansweredRelayOn(t, b.reads.URL(), "test.review.nobody-asks-this")
	g.cfg.client = setupPublishTestClientOn(t, g.relay.URL(), bus.WithReconnectWait(10*time.Millisecond), bus.WithClock(clock.Real()),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(g.met), "listener"))
	g.cfg.clock = clock.Real()
	keepEndedOnOtherRoles(t, b.direct, "review-front", 3)
	g.block.From = streamLastSeq(t, b.direct) + 1
	g.inside = b.keep(t, blockedFirst, "inside")
	g.block.Through = streamLastSeq(t, b.direct)
	keepEndedOnOtherRoles(t, b.direct, "review-end", 3)
	b.reads.Block(g.block)
	g.term = g.cfg.roleKeepDrains.walks.startTerm()
	return g
}

// pass is one turn of the loop of startKeptRoleWalks and the sweep behind it, with the loop's own copy of the sweep.
func (g *reviewGap) pass(t *testing.T, ctx context.Context) (given bool) {
	t.Helper()
	walks := &g.cfg.roleKeepDrains.walks
	walks.sweepComesDue()
	term, sweep := walks.nextSweep()
	if term == nil {
		t.Fatal("UNKNOWN: no sweep is due")
	}
	walk, walked := walkKeptRoles(ctx, g.cfg, &sweep)
	if walk == nil {
		g.began = append(g.began, "given up")
		return false
	}
	g.began = append(g.began, fmt.Sprint(walk.began))
	walks.handToSweep(term, keptSweepPass{sweep: sweep, walk: walk, walked: walked})
	pass := <-term.walked
	sweepWalkedRoles(testwait.Context(t), g.cfg, &pass.sweep, pass.walk, pass.walked)
	for range roleKeepSweepHandovers {
		pass.sweep.slots <- struct{}{}
	}
	for range roleKeepSweepHandovers {
		<-pass.sweep.slots
	}
	walks.swept(term, pass.sweep)
	return true
}

func (g *reviewGap) formerLeaderAnswersTheCount(t *testing.T) {
	t.Helper()
	walks, asked := &g.cfg.roleKeepDrains.walks, atomic.Int32{}
	hook := func(filter string) {
		if filter == bus.KeptFilter() && asked.Add(1) == 2 {
			walks.forgetFormer(walks.view(keptLane{role: blockedFirst}, 0).led.leader)
		}
	}
	g.onInfo.Store(&hook)
	if !g.pass(t, testwait.Context(t)) || asked.Load() < 2 {
		t.Fatalf("UNKNOWN: the first pass was given up, or asked for %d counts", asked.Load())
	}
	g.onInfo.Store(nil)
	if stretches := walks.view(keptLane{role: blockedFirst}, 0).led.stretches; len(stretches) != 0 {
		t.Fatalf("UNKNOWN: the former leader's answer left the notes %+v", stretches)
	}
}

func (g *reviewGap) told(t *testing.T, name string) {
	t.Helper()
	for range 4 {
		g.pass(t, testwait.Context(t))
	}
	gaps := g.cursor(t, blockedFirst).Gaps
	lines := linesIn(g.lane.harness.logs.String(), keptGapLine, map[string]any{"role": blockedFirst, "level": "ERROR"})
	counted := (&blockedLanes{met: g.met}).counted(t)
	t.Logf("OUTCOME gap %s: block %+v, passes began at %v, gaps %+v, ERROR lines %d, counted %d", name, g.block, g.began, gaps, len(lines), counted)
	if !slices.Equal(gaps, []bus.KeptGap{g.block}) || len(lines) == 0 || counted == 0 {
		t.Errorf("the role is never told of: gaps %+v, %d lines, %d counted", gaps, len(lines), counted)
	}
}

func (g *reviewGap) beforeTheBlock(do func()) *atomic.Bool {
	done := &atomic.Bool{}
	g.reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptFilter() && read.Seq < g.block.From && !done.Swap(true) {
			do()
		}
	})
	return done
}

func TestReviewGapARoleWhoseOnlyMessageLiesInTheBlockIsToldOfAfterAFormerLeadersAnswer(t *testing.T) {
	t.Parallel()
	g := newReviewGap(t)
	g.formerLeaderAnswersTheCount(t)
	g.told(t, "A former leader answers the count")
}

func TestReviewGapTheStartIsNotLostWithAPassThatIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		fail func(g *reviewGap, cancel func())
	}{
		{"the pass ends before the block", func(_ *reviewGap, cancel func()) { cancel() }},
		{"the connection is cut for 15 s", func(g *reviewGap, _ func()) {
			g.relay.Cut()
			time.AfterFunc(15*time.Second, g.relay.Restore)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newReviewGap(t)
			g.formerLeaderAnswersTheCount(t)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			failed := g.beforeTheBlock(func() { row.fail(g, cancel) })
			given := g.pass(t, ctx)
			t.Logf("OUTCOME gap B %s: failed before the block %t, the pass reached the sweep %t", row.name, failed.Load(), given)
			testwait.Eventually(t, "the listener to be connected", g.cfg.client.Connection().IsConnected)
			g.told(t, "B "+row.name)
		})
	}
}

func TestReviewGapABlockThatOpensAgainIsReadAlsoAfterAPassThatIsGivenUp(t *testing.T) {
	t.Parallel()
	g := newReviewGap(t)
	g.hold(t, blockedFirst)
	for range 3 {
		g.pass(t, testwait.Context(t))
	}
	if gaps := g.cursor(t, blockedFirst).Gaps; !slices.Equal(gaps, []bus.KeptGap{g.block}) {
		t.Fatalf("UNKNOWN: before the block opens the gaps are %+v", gaps)
	}
	g.reads.Heal()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	failed := g.beforeTheBlock(cancel)
	given := g.pass(t, ctx)
	for range 4 {
		g.pass(t, testwait.Context(t))
	}
	t.Logf("OUTCOME gap E the block opens, and the next pass is given up (%t, reached the sweep %t): passes began at %v, handed %v, cursor %+v",
		failed.Load(), given, g.began, g.handed(blockedFirst), g.cursor(t, blockedFirst))
	g.requireHanded(t, "once the block can be read", blockedFirst, g.inside)
}

func TestReviewGapAnOrdinaryChangeOfTheLeaderBringsOneWholeWalk(t *testing.T) {
	t.Parallel()
	g := newReviewGap(t)
	g.reads.Heal()
	g.hold(t, blockedFirst)
	for range 3 {
		g.pass(t, testwait.Context(t))
	}
	g.term.sweep.leader.Name = "former"
	leadAnew(g.cfg, &g.term.sweep)
	before := len(g.began)
	for range 3 {
		g.pass(t, testwait.Context(t))
	}
	after := g.began[before:]
	t.Logf("OUTCOME gap C passes began at %v, and after another server leads at %v", g.began[:before], after)
	if after[0] != "0" || after[1] == "0" || after[2] == "0" {
		t.Errorf("after the change the passes began at %v, want one from the start alone", after)
	}
}
