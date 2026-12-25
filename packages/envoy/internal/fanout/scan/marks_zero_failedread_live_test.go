//go:build natslive

package scan_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFailedMarksOnReadHoldsOnlyMarkActs(t *testing.T) {
	t.Parallel()

	t.Run("wake-key missing: copies and checkpoints go on, the mark waits, planted_key reads 1", func(t *testing.T) {
		// marks-reconciled names both identities, as the never-on settle leaves it, so only the
		// failed read's hold stands between the mark and its answer.
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, reconciled: true, object: http.StatusForbidden})
		sid := w.sessionIn(t, "ses_failed_read", 0)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		testwait.Until(t, "the start guard to answer", func() (scan.GuardAnswer, bool) {
			a := r.MarkStats().GuardLastAnswer
			return a, a == scan.GuardAnswered
		})
		w.requireCopying(t, sid)
		awaitPlanted(t, r.Partition, "partition 0's planted_key naming the failed marks-on read", "marks-on-object")
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "while the marks-on read fails", sid, id, 3*time.Second)
		if _, _, ok := w.record(t, sid); ok {
			t.Fatalf("a record of %s stands while the marks-on read fails, want none", sid)
		}
		w.object.status.Store(http.StatusOK)
		testwait.Until(t, "the gate to answer On once the read answers", func() (scan.GateAnswer, bool) {
			a := r.MarksGate().MarksOn(testnats.Context(t))
			return a, a == scan.GateAnswer(scan.On{})
		})
		retry := w.markAnswered(t, sid, 1, 1)
		if retry.Applied == nil {
			t.Fatalf("the owner's retry once the read answers is answered %+v, want applied", retry)
		}
		awaitPlanted(t, r.Partition, "planted_key cleared once wake-key reads")
	})

	t.Run("wake-key missing, a 503 the client retries: partition 0 goes on as for a failed read", func(t *testing.T) {
		// The client retries a 503 until the read's context ends, so only marksobject.ReadTimeout
		// ends each of partition 0's reads.
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, reconciled: true, object: http.StatusServiceUnavailable})
		sid := w.sessionIn(t, "ses_retried_read", 0)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.requireCopying(t, sid)
		awaitPlanted(t, r.Partition, "partition 0's planted_key naming the retried marks-on read", "marks-on-object")
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "while the marks-on read is retried", sid, id, 3*time.Second)
		w.object.status.Store(http.StatusOK)
		testwait.Until(t, "the gate to answer On once the read answers", func() (scan.GateAnswer, bool) {
			a := r.MarksGate().MarksOn(testnats.Context(t))
			return a, a == scan.GateAnswer(scan.On{})
		})
		if retry := w.markAnswered(t, sid, 1, 1); retry.Applied == nil {
			t.Fatalf("the owner's retry once the read answers is answered %+v, want applied", retry)
		}
	})
}

func TestAFailedMarksOnReadHoldsOnlyMarkActsWhileWakeKeyReads(t *testing.T) {
	t.Parallel()
	t.Run("wake-key read: a failed read holds nothing", func(t *testing.T) {
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusForbidden})
		sid := w.sessionIn(t, "ses_failed_read_keyed", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("with wake-key read and the marks-on read failing the mark is answered %+v, want applied", answer)
		}
		if n := w.object.reads.Load(); n != 0 {
			t.Fatalf("partition 0 read the marks-on object %d times while wake-key reads, want none", n)
		}
		if _, _, ok := w.key(t, native.FanoutBucket, native.WakeKeyKey); !ok {
			t.Fatalf("wake-key is gone, want it kept")
		}
	})
}
