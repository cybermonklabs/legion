package sessionmove_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type backStory struct {
	name  string
	begun bool
	set   func(n *nativeSide)
	stays bool
	ends  int
	needs string
	acts  func(n *nativeSide)
}

func backStories() []backStory {
	other, third := strings.Repeat("d", 32), strings.Repeat("c", 32)
	atStep := func(step native.TransferStep, do func(n *nativeSide)) func(*nativeSide) {
		return func(n *nativeSide) { n.on(n.step(step), func() { do(n) }) }
	}
	ledToNative := func(step native.TransferStep) backStory {
		return backStory{
			name: "another request sets native at the step " + string(step), ends: 1, needs: "other_path",
			set:  atStep(step, func(n *nativeSide) { n.Move(other, native.SideNative) }),
			acts: func(n *nativeSide) { n.Move(third, native.SideLegacy) },
		}
	}
	return []backStory{
		{name: "a whole way back", ends: 1},
		{name: "of a session that began on native", begun: true, ends: 1},
		{name: "of a session without a list", begun: true, set: func(n *nativeSide) { n.entries, n.copies, n.finished = nil, nil, 0 }},
		{name: "of a session that was replaced", set: func(n *nativeSide) {
			n.handsOver(620)
			n.copies, n.finished, n.mine = []uint64{520, 610}, 2, []uint64{520, 610, 700, 880}
		}, ends: 1},
		{name: "while the stores cannot be read", set: func(n *nativeSide) {
			n.during(native.TransferStepRead, 20*time.Minute, func() { n.storesErr = errStores }, func() { n.storesErr = nil })
		}, ends: 1},
		{name: "while the read service is down", set: func(n *nativeSide) {
			n.during(native.TransferStepEnd, 5*time.Minute, n.countIsDown, func() { n.answers = nil })
		}, ends: 1},
		{name: "with a new list at the end", set: atStep(native.TransferStepEnd, func(n *nativeSide) { n.states(n.append(), 1, taken) }), ends: 1},
		{name: "with a list that the log loses", set: func(n *nativeSide) {
			n.states(750, 1, taken)
			n.on(n.step(native.TransferStepEnd), func() { n.entries = n.entries[:1] })
		}, ends: 1},
		{name: "with a doubt about fan-out", set: func(n *nativeSide) { n.on(n.closes(), func() { n.gone[895] = true }) }, ends: 1},
		{name: "another request sets legacy", set: func(n *nativeSide) {
			n.on(n.asks(native.SideLegacy), func() {
				if len(n.Changes) == 1 {
					n.Move(other, native.SideLegacy)
				}
			})
		}, ends: 1},
		ledToNative(native.TransferStepLogins), ledToNative(native.TransferStepRead), ledToNative(native.TransferStepEnd),
		{name: "that is refused", stays: true, set: func(n *nativeSide) {
			n.on(n.asks(native.SideLegacy), func() { n.Programs = []native.Side{native.SideNative} })
		}},
		{name: "that is refused, of a session that began on native", begun: true, stays: true, set: func(n *nativeSide) {
			n.on(n.asks(native.SideLegacy), func() { n.Programs = []native.Side{native.SideNative} })
		}},
	}
}

func (s backStory) side(t testing.TB) *nativeSide {
	n := onNative(t)
	if s.begun {
		n = begunOnNative(t)
	}
	if s.set != nil {
		s.set(n)
	}
	return n
}

func (s backStory) finish(t testing.TB, n *nativeSide, gap time.Duration) output {
	t.Helper()
	acted := false
	for range 6 {
		out := n.goBack()
		n.watch()
		switch {
		case out.died && s.stays && n.raw != nil && n.record().State == native.TransferClosed && n.record().To == native.SideLegacy:
			return out
		case out.died:
			n.clock.Advance(gap)
		case out.Code == sessionmove.ExitRefused && n.mode == losesTheAnswer && strings.Contains(out.Text, "Nothing was written.\n"):
		case out.Code == sessionmove.ExitDone, s.stays && out.Code == sessionmove.ExitRefused:
			return out
		case s.needs == "" || acted || !strings.Contains(out.Text, "  "+s.needs+": "):
			t.Fatalf("the run ended with %d and\n%s%s", out.Code, out.progress, out.Text)
		default:
			acted = true
			s.acts(n)
		}
	}
	t.Fatalf("the move has not ended after six runs, and its record is\n%s", n.raw)
	return output{}
}

func (s backStory) requireOneSide(t testing.TB, n *nativeSide, out output) {
	t.Helper()
	record, side := n.record(), native.SideLegacy
	if s.stays {
		side = native.SideNative
	}
	changes := len(n.Changes)
	if record.State != native.TransferClosed || n.Path != string(side) || (record.Change == nil) != (changes == 0) ||
		record.Change != nil && (record.Change.Side != side || record.Change.Place != uint64(changes)) {
		t.Fatalf("after %d changes the sign-in service says %s, and the record is\n%s\nThe output was\n%s%s", changes, n.Path, n.raw, out.progress, out.Text)
	}
	if s.stays {
		if n.ends != 0 || len(n.servedFrom) > 0 || record.Change != nil && record.Change.Start.Seq != stayStart {
			t.Errorf("the session stays on native after %d ends, the old side has served it from %v, and the record is\n%s", n.ends, n.servedFrom, n.raw)
		}
		return
	}
	if back := record.Change.Start.Back; n.ends != s.ends || back != nil && back.EndOwed != nil {
		t.Errorf("after %d ends, want %d, the record is\n%s", n.ends, s.ends, n.raw)
	}
	n.requireNoMailLost()
}

// TestAWayBackCutAnywhereEndsOnOneSide cuts a run at each of its outside calls, as TestAMoveCutAnywhereEndsOnOneSide
// does. The stand-in holds both sides to one at a time all along.
func TestAWayBackCutAnywhereEndsOnOneSide(t *testing.T) {
	t.Parallel()
	for _, s := range backStories() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			whole := s.side(t)
			s.requireOneSide(t, whole, s.finish(t, whole, 0))
			for _, at := range cutsOf(whole.trace) {
				for _, mode := range []cutMode{diesBefore, diesAfter, losesTheAnswer, getsThroughLate} {
					for _, gap := range []time.Duration{0, 20 * time.Minute, time.Hour} {
						if mode == losesTheAnswer && gap > 0 || mode != diesAfter && gap == time.Hour {
							continue
						}
						t.Run(fmt.Sprintf("%s call %d, %s, %s later", mode, at, whole.trace[at-1], gap), func(t *testing.T) {
							n := s.side(t)
							n.cutAt, n.mode = at, mode
							out := s.finish(t, n, gap)
							raw, path, changes, ends := string(n.raw), n.Path, len(n.Changes), n.ends
							n.deliverLate()
							if string(n.raw) != raw || n.Path != path || len(n.Changes) != changes || n.ends != ends {
								t.Errorf("what the dead run had sent changed the ended move: the path is %s, after %s, %d ends after %d, and the record\n%s\nafter\n%s", n.Path, path, n.ends, ends, n.raw, raw)
							}
							s.requireOneSide(t, n, out)
						})
					}
				}
			}
		})
	}
}
