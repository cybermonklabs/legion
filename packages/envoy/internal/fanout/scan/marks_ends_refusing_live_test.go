//go:build natslive

package scan_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// refusingStarts start partition 0 of cfg, whose marks they may change first, where fan-out refuses
// each new mark off while the mark stores read: with ENVOY_FANOUT_MARKS off, and with the start guard
// unanswered, its probe refused on a connection of its own.
var refusingStarts = []struct {
	name  string
	start func(*testing.T, *marksWorld, scan.Config, *scan.MarksLoopConfig)
}{
	{"the setting off", func(t *testing.T, w *marksWorld, cfg scan.Config, marks *scan.MarksLoopConfig) {
		marks.Setting = false
		w.startVia(t, cfg, nil)
	}},
	{"the start guard unanswered", func(t *testing.T, w *marksWorld, cfg scan.Config, _ *scan.MarksLoopConfig) {
		conn, proxy := w.rig.ConnectFanout(t, 0)
		guardConn, guard := w.rig.ConnectFanout(t, 0)
		guard.RefuseRequests("$JS.API.STREAM.INFO.KV_"+native.MarksBucket, "")
		p, err := scan.ActivateGuardedBy(testnats.Context(t), conn, &bus.Client{Conn: guardConn}, w.pinnedThrough(t, proxy, cfg), 0)
		if err != nil {
			t.Fatalf("activate partition 0 with its start guard refused: %v", err)
		}
		runUntilEnd(t, p)
	}},
}

// ENVOY_FANOUT_MARKS and the start guard decide only a new mark's answer: under an owner whose
// setting is off, and again under one whose guard is unanswered while the mark stores read, as
// between two of its probes, a new mark is answered refused: off, while each end of a mark that
// stands applies and is answered: the owner's (a) and (b), the session's own retirement (c) and the
// move back's retire (m), which answers done only once its record reads ended (m).
func TestEveryEndAppliesWhileNewMarksAreRefused(t *testing.T) {
	t.Parallel()
	for _, row := range refusingStarts {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			byA, byB := w.sessionIn(t, "ses_refusing_a", 0), w.sessionIn(t, "ses_refusing_b", 0)
			byC, byM := w.sessionIn(t, "ses_refusing_c", 0), w.sessionIn(t, "ses_refusing_m", 0)
			w.owned(t, byA, ctxN(1), 1)
			w.owned(t, byB, ctxN(2), 1)
			own, moved := w.owned(t, byC, ctxN(3), 1), w.owned(t, byM, ctxN(4), 1)
			on := w.activate(t, 0, w.marksConfig("fanout-on", marksOn()), 0)
			awaitGate(t, on.Partition)
			for _, sid := range []string{byA, byB, byC, byM} {
				if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
					t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
				}
			}
			w.stopPastMarks(t, on)

			marks := marksOn()
			cfg, step := w.retiringConfig("fanout-refusing", marks)
			row.start(t, w, cfg, marks)
			fresh := w.sessionIn(t, "ses_refusing_new", 0)
			w.owned(t, fresh, ctxN(5), 1)
			if answer := w.markAnswered(t, fresh, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
				t.Fatalf("a new mark is answered %+v, want refused: off", answer)
			}

			w.putOwnerEnd(t, byA, native.MarkEndCaseA, 1, 1)
			w.putOwnerEnd(t, byB, native.MarkEndCaseB, 1, 1)
			own.Retire()
			for sid, endCase := range map[string]string{byA: native.MarkEndCaseA, byB: native.MarkEndCaseB} {
				if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, endCase, 1) {
					t.Errorf("the owner's end (%s) of %s is answered %+v, want ended", endCase, sid, answer)
				}
				w.awaitEnded(t, sid, endCase, 1)
			}
			w.awaitEndC(t, byC, 1)
			w.retireRequested(t, step, byM, moved)
			step.AwaitDone(t, "the move back", byM)
			w.requireEndedM(t, "at retire's first done", byM, 1, 1)
		})
	}
}
