//go:build natslive

package scan_test

import (
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// writeBackLogs are the "marks: write-back pending" lines logs holds for session sid, each as its
// attributes' values.
func writeBackLogs(logs *logtest.Recorder, sid string) []map[string]string {
	var out []map[string]string
	for _, r := range logs.Records() {
		if r.Level != slog.LevelWarn || r.Message != "marks: write-back pending" {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		if attrs["session"] == sid {
			out = append(out, attrs)
		}
	}
	return out
}

// requireOneWriteBackLog fails the test unless logs holds exactly one "marks: write-back pending"
// line for sid, naming the pending mark's session, owner, actor UID, binding generation and N.
func requireOneWriteBackLog(t *testing.T, what string, logs *logtest.Recorder, sid string, m native.MarkRecord) {
	t.Helper()
	lines := writeBackLogs(logs, sid)
	want := map[string]string{
		"session": sid, "owner": m.Owner, "actor": m.Actor,
		"binding_generation": strconv.FormatUint(m.BindingGeneration, 10), "n": strconv.FormatUint(m.N, 10),
	}
	if len(lines) != 1 {
		t.Errorf("%s: fan-out logged %d write-back pending lines for %s, want one: %v", what, len(lines), sid, lines)
		return
	}
	for k, v := range want {
		if lines[0][k] != v {
			t.Errorf("%s: the write-back pending line names %s %q, want %q: %v", what, k, lines[0][k], v, lines[0])
		}
	}
}

// awaitHeld waits until p's MarkStats counts n held sessions.
func awaitHeld(t *testing.T, what string, p *scan.Partition, n int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		held := p.MarkStats().Held
		return held, held == n
	})
}

// A written-back pending view counts as held: the partition's MarkStats held count holds the
// session from the reconcile's write-back until EndPending, and fan-out logs the session, owner,
// actor UID, binding generation and N from pending once, when it first counts it held; after a
// restart the view set again from pending is counted and logged again, and the owner's retry of
// that N ends it, EndPending called and the session counted no more.
func TestAWriteBackPendingViewCountsAsHeld(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_held_count", 0)
	w.owned(t, sid, ctxN(1), 1)
	held := standingRecord(w.notifications, 1, 1)
	w.putMarkRecord(t, sid, held)
	raise := standingRecord(w.notifications, 2, 3)
	raise.Version, raise.Term = 2, earlierTerm
	w.putCopy(t, sid, native.MarkCopy{Record: &raise})

	start := func(logs *logtest.Recorder, seam *scan.RecordingPendingSeam) *activated {
		t.Helper()
		marksCfg := marksOn()
		marksCfg.Pending = seam
		cfg := w.marksConfig("fanout-a", marksCfg)
		cfg.Logger = slog.New(logs)
		a := w.activate(t, 0, cfg, 0)
		awaitGate(t, a.Partition)
		return a
	}

	firstLogs, firstSeam := &logtest.Recorder{}, &scan.RecordingPendingSeam{}
	first := start(firstLogs, firstSeam)
	awaitWrittenBack(t, first.Partition, sid, 2)
	if c, ok := w.copyOf(t, sid); !ok || c.Pending == nil || c.Pending.N != 2 {
		t.Fatalf("the raise's copy is %+v (found %t), want it written back holding the raise of N 2 as pending", c, ok)
	}
	// The partition reads the record again at one and two seconds; neither read logs again.
	time.Sleep(3 * time.Second)
	requireOneWriteBackLog(t, "after the write-back", firstLogs, sid, raise)
	if n := first.MarkStats().Held; n != 1 {
		t.Errorf("after the write-back MarkStats counts %d held sessions, want the written-back session", n)
	}
	first.stop()

	againLogs, againSeam := &logtest.Recorder{}, &scan.RecordingPendingSeam{}
	again := start(againLogs, againSeam)
	awaitWrittenBack(t, again.Partition, sid, 2)
	time.Sleep(3 * time.Second)
	requireOneWriteBackLog(t, "after the restart", againLogs, sid, raise)
	if n := again.MarkStats().Held; n != 1 {
		t.Errorf("after the restart MarkStats counts %d held sessions, want the session whose view it set again from pending", n)
	}
	testwait.Until(t, "SetPending again at the written-back mark's source", func() ([]scan.PendingCall, bool) {
		return againSeam.Calls(), slices.Contains(againSeam.Calls(), scan.PendingCall{Sid: sid, Pos: positionOf(raise.Source)})
	})

	if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
		t.Fatalf("the owner's retry of N 2 is answered %+v, want applied", answer)
	}
	testwait.Until(t, "EndPending once the owner's retry decided the mark", func() ([]scan.PendingCall, bool) {
		return againSeam.Calls(), slices.Contains(againSeam.Calls(), scan.PendingCall{Sid: sid, End: true})
	})
	awaitHeld(t, "the session counted held no more after EndPending", again.Partition, 0)
	if lines := writeBackLogs(againLogs, sid); len(lines) != 1 {
		t.Errorf("after the owner's retry fan-out logged %d write-back pending lines since the restart, want one", len(lines))
	}
	if rec := w.awaitRecord(t, sid, 2); rec.Owner != nativeaccounts.RigOwner {
		t.Errorf("the retry wrote %+v, want the owner's record of N 2", rec)
	}
}
