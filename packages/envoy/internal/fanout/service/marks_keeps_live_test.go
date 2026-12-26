//go:build natslive

package service_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The service hands Options.Marks.EndedStreamAge to each partition's mark step: a record that the
// session's own retirement ended by (c) goes once that age has passed after its end, not at
// scan.DefaultEndedStreamAge.
func TestTheEndedStreamAgeReachesTheMarkStep(t *testing.T) {
	t.Parallel()
	const age = 3 * time.Second
	w := startMarksWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_keeps_ended_c", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	caller := newTurnCaller()
	opts := w.marksOptions("replica-a")
	opts.HoldHooks.Turn = caller.turn
	opts.Marks.EndedStreamAge = age
	r := w.run(t, 0, opts, nil)
	w.awaitGate(t, r, caller)
	w.awaitRegistered(t, c)
	id, _ := w.mark(t, sid, 1, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
	}
	c.Retire()
	for {
		rec, ok := w.record(t, sid)
		if ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseC {
			break
		}
		if !ok {
			t.Fatalf("the record of %s went before its end (c) applied", sid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	ended := time.Now()
	for {
		if _, ok := w.record(t, sid); !ok {
			break
		}
		if since := time.Since(ended); since > 10*age {
			t.Fatalf("the record of %s ended (c) still stands %s after its end, want it gone once EndedStreamAge %s has passed", sid, since, age)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if took := time.Since(ended); took < age-time.Second {
		t.Errorf("the record of %s ended (c) went %s after its end, before EndedStreamAge %s", sid, took, age)
	}
}
