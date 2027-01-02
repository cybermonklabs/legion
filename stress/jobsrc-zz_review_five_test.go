package main

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (g *reviewGap) leads(t *testing.T) (leads, former bus.StreamLeader) {
	t.Helper()
	leads = g.cfg.roleKeepDrains.walks.view(keptLane{role: blockedFirst}, 0).led.leader
	former = leads
	former.Since = former.Since.Add(time.Minute)
	return leads, former
}

func TestReviewGapAnAnswerBetweenTheFlagAndTheWalkLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		opens bool
		do    func(g *reviewGap, leads, former bus.StreamLeader)
	}{
		{"a drain hears a former leader", false, func(g *reviewGap, _, former bus.StreamLeader) {
			g.cfg.roleKeepDrains.walks.closed(bus.KeptCount{Leader: former}, 0)
		}},
		{"a drain finds the block open", true, func(g *reviewGap, leads, _ bus.StreamLeader) {
			g.reads.Heal()
			g.cfg.roleKeepDrains.walks.forgetUnread(leads)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newReviewGap(t)
			g.countFails.Store(2)
			g.pass(t, testwait.Context(t))
			g.countFails.Store(0)
			led := g.cfg.roleKeepDrains.walks.view(keptLane{role: blockedFirst}, 0).led
			if !slices.Equal(led.stretches, []bus.KeptGap{g.block}) || g.term.sweep.from <= g.block.Through || len(g.cursor(t, blockedFirst).Gaps) != 0 {
				t.Fatalf("UNKNOWN: after the first pass the notes are %+v, the start %d, the cursor %+v", led.stretches, g.term.sweep.from, g.cursor(t, blockedFirst))
			}
			leads, former := g.leads(t)
			g.hold(t, blockedFirst)
			newer := g.keep(t, blockedFirst, "behind")
			mark, done := g.term.sweep.mark.Sequence, atomic.Bool{}
			g.reads.Before(func(read bustest.StoredRead) {
				if read.Seq == mark && !done.Swap(true) {
					row.do(g, leads, former)
				}
			})
			for range 6 {
				g.pass(t, testwait.Context(t))
			}
			cursor, handed := g.cursor(t, blockedFirst), g.handed(blockedFirst)
			t.Logf("OUTCOME five %s: in the window %t, block %d, passes began at %v, handed %v, cursor through %d with %d gaps",
				row.name, done.Load(), g.block.From, g.began, handed, cursor.Kept, len(cursor.Gaps))
			if !done.Load() {
				t.Fatal("UNKNOWN: no pass read its mark")
			}
			if row.opens {
				if !slices.Contains(handed, g.inside) || !slices.Contains(handed, newer) {
					t.Errorf("the holder has %v, want %s too, which could be read", handed, g.inside)
				}
				return
			}
			if !slices.Equal(cursor.Gaps, []bus.KeptGap{g.block}) || !slices.Contains(handed, newer) {
				t.Errorf("the older message is lost: handed %v, the cursor is %+v, want a gap at %+v", handed, cursor, g.block)
			}
		})
	}
}

func TestReviewGapOneLateAnswerBringsOneWholeWalk(t *testing.T) {
	t.Parallel()
	g := newReviewGap(t)
	walks, asked := &g.cfg.roleKeepDrains.walks, atomic.Int32{}
	hook := func(filter string) {
		if filter == bus.KeptFilter() && asked.Add(1) == 2 {
			_, former := g.leads(t)
			walks.closed(bus.KeptCount{Leader: former}, 0)
		}
	}
	g.onInfo.Store(&hook)
	g.pass(t, testwait.Context(t))
	g.onInfo.Store(nil)
	for range 4 {
		g.pass(t, testwait.Context(t))
	}
	whole := 0
	for _, began := range g.began[1:] {
		if began == "0" {
			whole++
		}
	}
	gaps := g.cursor(t, blockedFirst).Gaps
	t.Logf("OUTCOME five G one late answer: passes began at %v, gaps %d", g.began, len(gaps))
	if whole != 1 || !slices.Equal(gaps, []bus.KeptGap{g.block}) {
		t.Errorf("one late answer brings %d whole walks, want one; the gaps are %+v", whole, gaps)
	}
}
