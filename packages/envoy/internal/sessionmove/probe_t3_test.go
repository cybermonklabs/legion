package sessionmove_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (w *world) shown() string {
	return fmt.Sprintf("path %s, %d changes, consumer %t, record %s", w.Path, len(w.Changes), w.consumer, w.raw)
}

func TestProbeNativeBetweenTheTwoLooks(t *testing.T) {
	w := newWorld(t)
	w.on(w.step(native.TransferStepRead), w.turnsBack)
	w.on(w.step(native.TransferStepOldSide), func() {
		w.placeErr = nil
		w.before("look at the old side", func() { w.Move(otherMove, native.SideNative) })
	})
	out := w.run(context.Background(), sessionmove.Command{})
	t.Logf("exit %d\n%s\n%s", out.Code, out.Text, w.shown())
	if out.Code != sessionmove.ExitOpen || w.record().State != native.TransferOpen || !w.consumer {
		t.Errorf("the record closed on the old side while the sign-in says %s", w.Path)
	}
	w.Move(strings.Repeat("d", 32), native.SideLegacy)
	out = w.run(context.Background(), sessionmove.Command{})
	if out.Code != sessionmove.ExitRefused || w.record().State != native.TransferClosed || w.record().Change.Side != native.SideLegacy {
		t.Errorf("after the person's act: exit %d\n%s\n%s", out.Code, out.Text, w.shown())
	}
}

func TestProbeEachRequestCut(t *testing.T) {
	whole := newWorld(t)
	whole.run(context.Background(), sessionmove.Command{})
	n := 0
	for i, name := range whole.trace {
		if !strings.HasPrefix(name, "ask for") {
			continue
		}
		n++
		for _, mode := range []cutMode{diesBefore, diesAfter, losesTheAnswer, getsThroughLate} {
			w := newWorld(t)
			w.cutAt, w.mode = i+1, mode
			var out output
			for range 3 {
				if out = w.run(context.Background(), sessionmove.Command{}); !out.died {
					break
				}
			}
			w.deliverLate()
			if out.Code != sessionmove.ExitDone || w.Path != "native" || w.consumer || w.deletes != 1 || w.record().State != native.TransferClosed || len(w.Changes) != 1 {
				t.Errorf("request %d, %s: exit %d\n%s\n%s", n, mode, out.Code, out.Text, w.shown())
			}
		}
	}
	t.Logf("%d requests cut", n)
}

func TestProbeANewLinkBetweenALostAnswerAndItsRepeat(t *testing.T) {
	w := newWorld(t)
	for i, name := range func() []string { o := newWorld(t); o.run(context.Background(), sessionmove.Command{}); return o.trace }() {
		if name == "ask for native" {
			w.cutAt = i + 1
			break
		}
	}
	w.mode = losesTheAnswer
	set := false
	w.on(func() bool { return len(w.Changes) == 1 && w.record().Change == nil }, func() { set = true; w.Link = w.NewLink() })
	out := w.run(context.Background(), sessionmove.Command{})
	t.Logf("set %t, exit %d\n%s%s\n%s", set, out.Code, out.progress, out.Text, w.shown())
	if !set || out.Code != sessionmove.ExitDone || w.Path != "native" || len(w.Changes) != 1 {
		t.Error("the repeat did not go on")
	}
}

func TestProbeTheServiceIsClosedWhileTheLoginsEnd(t *testing.T) {
	w := newWorld(t)
	w.failsFrom(w.step(native.TransferStepLogins), 40*time.Minute, &sessionmove.Unanswered{Closed: true, Err: errDown})
	out := w.run(context.Background(), sessionmove.Command{})
	t.Logf("exit %d\n%s%s", out.Code, out.progress, out.Text)
	if out.Code != sessionmove.ExitDone || w.record().Change.Start.Seq != 480 {
		t.Error(w.shown())
	}
}

func TestProbeAnotherMoveThereAndBackBeforeTheFirstRequest(t *testing.T) {
	w := newWorld(t)
	w.on(w.asks(native.SideNative), func() {
		w.Move(otherMove, native.SideNative)
		w.Move(strings.Repeat("d", 32), native.SideLegacy)
	})
	out := w.run(context.Background(), sessionmove.Command{})
	t.Logf("exit %d\n%s%s\n%s", out.Code, out.progress, out.Text, w.shown())
	record := w.record()
	if record.State != native.TransferClosed || w.Path != "legacy" || record.Change == nil || record.Change.Side != native.SideLegacy || !w.consumer || !record.Kept {
		t.Error("not on the old side")
	}
}

func TestProbeEachOpenEndIsOpen(t *testing.T) {
	for _, s := range stories() {
		if s.needs == "" {
			continue
		}
		w := s.world(t)
		out := w.run(context.Background(), sessionmove.Command{})
		for range 2 {
			if out.died {
				out = w.run(context.Background(), sessionmove.Command{})
			}
		}
		if out.Code != sessionmove.ExitOpen || w.record().State != native.TransferOpen || !strings.Contains(out.Text, "  "+s.needs+": ") || !strings.HasPrefix(out.Text, "still open: ") {
			t.Errorf("%s: exit %d\n%s\n%s", s.name, out.Code, out.Text, w.shown())
			continue
		}
		t.Logf("%s:\n%s", s.name, out.Text)
	}
}

func TestProbeAWholeMoveBetweenTheTwoFirstReads(t *testing.T) {
	w := newWorld(t)
	w.before("read the record", func() { w.run(context.Background(), sessionmove.Command{}) })
	out := w.run(context.Background(), sessionmove.Command{})
	t.Logf("exit %d\n%s", out.Code, out.Text)
	if !strings.HasPrefix(out.Text, "handed over: ") {
		t.Error("the run says something else than the state")
	}
}

func TestProbeAHangBeforeTheFirstRead(t *testing.T) {
	w := newWorld(t)
	w.before("read the path", func() { w.run(context.Background(), sessionmove.Command{}) })
	revision := uint64(0)
	w.on(func() bool { return w.raw != nil && w.record().State == native.TransferClosed }, func() { revision = w.revision })
	out := w.run(context.Background(), sessionmove.Command{})
	if !strings.HasPrefix(out.Text, "handed over: ") || w.revision != revision {
		t.Errorf("exit %d\n%s\n%s", out.Code, out.Text, w.shown())
	}
}
