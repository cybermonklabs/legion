//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
)

// owedReads is a stepped replica's seams on its owed reads: its stored-time reads fail through
// faults while FailStoredTimeReads holds them, and other, where set, answers its STREAM.INFO read.
type owedReads struct {
	faults fanouttest.StoredTimeFaults
	other  atomic.Pointer[bus.StreamStatus]
}

// config is holder's marks configuration with r's seams, the reconcile's listing held at listing.
func (r *owedReads) config(w *marksWorld, holder string, listing *seamHold) scan.Config {
	cfg := w.marksConfig(holder, marksOn())
	cfg.MarksHooks.BeforeStoredTime = r.faults.Hook(holder)
	cfg.MarksHooks.BeforeOwedInfo = func(context.Context, uint32) (*bus.StreamStatus, error) { return r.other.Load(), nil }
	if listing != nil {
		cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	}
	return cfg
}

// readOwed reads p's oldest owed source now and fails the test unless the read answers outcome.
func readOwed(t *testing.T, p *scan.Partition, what string, outcome scan.OwedOutcome) scan.OwedRead {
	t.Helper()
	read, err := p.ReadOwedNow(testnats.Context(t))
	if err != nil || read.Outcome != outcome {
		t.Fatalf("%s: ReadOwedNow = %+v, %v; want the outcome %d", what, read, err, outcome)
	}
	return read
}

// holdAfterFailure shuts p's gate while its stored-time reads fail, with a source owed so its
// at-once read needs one, and answers the frontier the hold sets.
func holdAfterFailure(t *testing.T, w *marksWorld, p *scan.Partition, r *owedReads, holder string) time.Time {
	t.Helper()
	w.directMail(t, w.sessionIn(t, "ses_owed_after", 0))
	fanouttest.FailStoredTimeReads(t, &r.faults, holder)
	if _, err := p.ReadOwedNow(testnats.Context(t)); err == nil {
		t.Fatal("ReadOwedNow answered with its stored-time read failed")
	}
	p.ShutGate(true)
	p.DrainMarks(testnats.Context(t))
	at, set := p.EndsFrontier()
	if !set {
		t.Fatal("no frontier once the gate shut")
	}
	return at
}

// A hold whose at-once owed read fails takes its time from the last read that answered since the
// acquisition, by that read's outcome alone: a nothing-owed read's server time less twice
// contracts.ClockSkewBound, exactly, though sources arrived since and the owed fields of an earlier
// read stay in OwedRead; an owed read's source's stored time; under another identity of
// ENVOY_NOTIFICATIONS, the earliest time. After a takeover whose acquisition read answered, the new
// owner's frontier is that read's oldest owed source's time, the first source above the committed
// checkpoint, never the hold's start; where the earlier owner's checkpoint names a source its
// session hold kept below the checkpoint, the frontier is that held source's stored time, from the
// new owner's last answered read.
func TestAFailedOwedReadTakesTheLastAnsweredRead(t *testing.T) {
	t.Parallel()
	t.Run("an owed read, a nothing-owed read, then the reads fail", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		var r owedReads
		p := w.stepped(t, r.config(w, "fanout-a", nil))
		ctx := testnats.Context(t)
		drainUntil(t, p, "the activation's hold to end", false)
		src := w.directMail(t, w.sessionIn(t, "ses_owed_first", 0))
		owed := readOwed(t, p, "with a source owed", scan.OwedSource)
		stepThrough(t, p, src)
		nothing := readOwed(t, p, "once the checkpoint passed the source", scan.OwedNothing)
		if nothing.Seq != owed.Seq || !nothing.StoredAt.Equal(owed.StoredAt) {
			t.Fatalf("the nothing-owed read %+v left the owed fields of %+v changed", nothing, owed)
		}
		at := holdAfterFailure(t, w, p, &r, "fanout-a")
		if want := nothing.NothingOwedAt.Add(-2 * contracts.ClockSkewBound); !at.Equal(want) {
			t.Fatalf("the frontier is %s, want the nothing-owed read's server time %s less twice the bound, %s", at, nothing.NothingOwedAt, want)
		}
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		if got := w.committedFrontier(t, 0); !got.Equal(at) {
			t.Fatalf("the commit carries %s, want %s", got, at)
		}
	})

	t.Run("a nothing-owed read, an owed read, then the reads fail", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		var r owedReads
		p := w.stepped(t, r.config(w, "fanout-a", nil))
		drainUntil(t, p, "the activation's hold to end", false)
		stepThrough(t, p, w.lastSeq(t))
		readOwed(t, p, "with every source committed", scan.OwedNothing)
		w.directMail(t, w.sessionIn(t, "ses_owed_second", 0))
		owed := readOwed(t, p, "with a source owed", scan.OwedSource)
		if at := holdAfterFailure(t, w, p, &r, "fanout-a"); !at.Equal(owed.StoredAt) {
			t.Fatalf("the frontier is %s, want the owed source's stored time %s", at, owed.StoredAt)
		}
	})

	t.Run("ENVOY_NOTIFICATIONS' identity changed after the last answered read", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		var r owedReads
		p := w.stepped(t, r.config(w, "fanout-a", nil))
		drainUntil(t, p, "the activation's hold to end", false)
		r.other.Store(&bus.StreamStatus{ID: "notifications-restored", FirstSequence: 1, LastSequence: 0, ServerTime: time.Now()})
		readOwed(t, p, "an empty stream under another identity", scan.OwedNothing)
		r.other.Store(nil)
		if at := holdAfterFailure(t, w, p, &r, "fanout-a"); !at.Equal(marks.EarliestFrontierAt) {
			t.Fatalf("the frontier is %s, want the earliest time %s", at, marks.EarliestFrontierAt)
		}
	})
}

func TestAFailedOwedReadTakesTheLastAnsweredReadAfterATakeover(t *testing.T) {
	t.Parallel()
	t.Run("after a takeover whose acquisition read answered", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		var r owedReads
		a := w.stepped(t, r.config(w, "fanout-a", nil))
		drainUntil(t, a, "the activation's hold to end", false)
		stepThrough(t, a, w.lastSeq(t))
		a.Close()
		first := w.directMail(t, w.sessionIn(t, "ses_owed_takeover", 0))
		listing := newSeamHold(t)
		b := w.stepped(t, r.config(w, "fanout-b", listing))
		if read, ok := b.LastOwedRead(); !ok || read.Outcome != scan.OwedSource || read.Seq != first {
			t.Fatalf("the new owner's acquisition read is %+v (answered %t), want the source %d owed", read, ok, first)
		}
		listing.Release()
		drainUntil(t, b, "the activation's hold to end", false)
		if at := holdAfterFailure(t, w, b, &r, "fanout-b"); !at.Equal(w.storedAt(t, first)) {
			t.Fatalf("the new owner's frontier is %s, want the stored time %s of the first source above the committed checkpoint", at, w.storedAt(t, first))
		}
	})

	// The earlier owner's checkpoint naming the held source is planted (plantLowestHeld), standing
	// for INFRA-8633's part (8) write. The new owner's first commit, at its start, names no held
	// source until part (8) writes it, so its stored-time reads fail from just after its
	// activation's read, the one that counts from the earlier owner's checkpoint: that read is the
	// last that answers.
	t.Run("a held source taken over from the earlier owner", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		var r owedReads
		held := w.heldBelowCheckpoint(t, r.config(w, "fanout-a", nil))
		w.plantLowestHeld(t, held)
		listing := newSeamHold(t)
		config := r.config(w, "fanout-b", listing)
		var reads atomic.Int32
		answer := config.MarksHooks.BeforeStoredTime
		config.MarksHooks.BeforeStoredTime = func(ctx context.Context, partition uint32, seq uint64) error {
			if reads.Add(1) > 1 {
				return errors.New("scan_test: the new owner's stored-time reads fail after its activation's")
			}
			return answer(ctx, partition, seq)
		}
		b := w.stepped(t, config)
		if read, ok := b.LastOwedRead(); !ok || read.Answered != scan.OwedSource || read.Seq != held {
			t.Fatalf("the new owner's last answered read is %+v (answered %t), want the held source %d owed", read, ok, held)
		}
		listing.Release()
		drainUntil(t, b, "the activation's hold to end", false)
		if at, want := holdAfterFailure(t, w, b, &r, "fanout-b"), w.storedAt(t, held); !at.Equal(want) {
			t.Fatalf("the new owner's frontier is %s, want the stored time %s of the held source %d", at, want, held)
		}
	})
}
