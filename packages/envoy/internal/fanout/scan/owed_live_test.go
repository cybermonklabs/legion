//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An owner's read of its partition's oldest owed source (scan.Partition.ReadOwedNow), with its
// STREAM.INFO and stored-time reads failed or answered through the seam (scan.MarksHooks):
//   - before the term's first answered read LastOwedRead answers false and the lag has no series;
//   - a source above the committed checkpoint that the owner has not taken is owed, with its own
//     stored time, sequence and the stream's identity, and the lag is now less that stored time;
//   - a failed stored-time read keeps the owed read and its lag;
//   - once the owner's checkpoint passes the source nothing is owed, with the read's server time and
//     identity, the owed values kept, and the lag is 0, also where the seam answers an empty stream
//     under another identity at a server time far from the replica's clock;
//   - a failed STREAM.INFO read, or a stale one, after nothing owed makes the latest outcome
//     unknown, which has no series, while the last answered outcome stays nothing owed.
func TestTheOwnersOwedReadAnswersAndKeepsItsLastAnsweredRead(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	var failInfo, failStoredTime atomic.Bool
	var answer atomic.Pointer[bus.StreamStatus]
	cfg := w.config("replica-a")
	cfg.LagReadEvery = time.Hour
	cfg.MarksHooks = scan.MarksHooks{
		BeforeOwedInfo: func(_ context.Context, partition uint32) (*bus.StreamStatus, error) {
			if partition != 0 {
				t.Errorf("the STREAM.INFO hook names partition %d, want 0", partition)
			}
			if failInfo.Load() {
				return nil, errors.New("the test fails the STREAM.INFO read")
			}
			return answer.Load(), nil
		},
		BeforeStoredTime: func(_ context.Context, partition uint32, _ uint64) error {
			if failStoredTime.Load() {
				return errors.New("the test fails the stored-time read")
			}
			return nil
		},
	}
	failInfo.Store(true)
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	t.Cleanup(p.Close)
	ctx := testnats.Context(t)

	read, ok := p.LastOwedRead()
	if ok || read.Outcome != scan.OwedUnknown {
		t.Fatalf("LastOwedRead before the term's first answered read = %+v, %t; want the outcome unknown and false", read, ok)
	}
	if lag, exported := read.Lag(time.Now()); exported {
		t.Fatalf("the lag before the term's first answered read is %v, want no series", lag)
	}

	failInfo.Store(false)
	commitThrough := func(seq uint64) {
		t.Helper()
		testwait.Until(t, "the owner to take every source through the last one stored", func() (uint64, bool) {
			if err := p.CopyStep(ctx); err != nil {
				t.Fatalf("the copy step: %v", err)
			}
			return p.DecidedThrough(), p.DecidedThrough() >= seq
		})
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		w.awaitCheckpoint(t, 0, seq)
	}
	commitThrough(w.topic(t, alpha))
	src := w.topic(t, alpha)
	storedAt := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, alpha).Time
	if read, err = p.ReadOwedNow(ctx); err != nil {
		t.Fatalf("ReadOwedNow with a source above the committed checkpoint: %v", err)
	}
	requireOwed(t, "with a source above the committed checkpoint", p, src, w.notifications, storedAt)

	failStoredTime.Store(true)
	if _, err := p.ReadOwedNow(ctx); err == nil {
		t.Fatal("ReadOwedNow answered with its stored-time read failed")
	}
	failStoredTime.Store(false)
	requireOwed(t, "after a failed stored-time read", p, src, w.notifications, storedAt)

	commitThrough(src)
	read = requireNothingOwed(t, "once the checkpoint passed the source", p, src, storedAt)
	if read.NothingOwedStreamID != w.notifications || read.NothingOwedAt.IsZero() {
		t.Fatalf("the nothing-owed read names the identity %q at %v, want %q at the leader's time", read.NothingOwedStreamID, read.NothingOwedAt, w.notifications)
	}

	far := time.Date(2031, 3, 4, 5, 6, 7, 0, time.UTC)
	answer.Store(&bus.StreamStatus{ID: "src-other", FirstSequence: 1, LastSequence: 0, ServerTime: far})
	read = requireNothingOwed(t, "with an empty stream under another identity", p, src, storedAt)
	if read.NothingOwedStreamID != "src-other" || !read.NothingOwedAt.Equal(far) {
		t.Fatalf("the nothing-owed read names the identity %q at %v, want src-other at %v, the answer's", read.NothingOwedStreamID, read.NothingOwedAt, far)
	}
	answer.Store(nil)

	failInfo.Store(true)
	if _, err := p.ReadOwedNow(ctx); err == nil {
		t.Fatal("ReadOwedNow answered with its STREAM.INFO read failed")
	}
	failInfo.Store(false)
	requireUnknownAfterNothingOwed(t, "after a failed STREAM.INFO read", p, src)

	requireNothingOwed(t, "once a read answers again", p, src, storedAt)
	answer.Store(&bus.StreamStatus{ID: w.notifications, FirstSequence: 1, LastSequence: src - 1, ServerTime: time.Now()})
	if _, err := p.ReadOwedNow(ctx); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("ReadOwedNow over a last sequence below the committed checkpoint: %v, want undecided", err)
	}
	answer.Store(nil)
	requireUnknownAfterNothingOwed(t, "after a stale STREAM.INFO answer", p, src)
}

// An owner reads its oldest owed source at its acquisition and again each LagReadEvery, so a source
// stored before it took the partition is owed from the acquisition, and once the owner's run copies
// it and commits past it a later read finds nothing owed.
func TestTheOwnerReadsItsOwedSourceAtItsAcquisitionAndEachInterval(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	cfg := w.config("replica-a")
	cfg.LagReadEvery = 200 * time.Millisecond
	src := w.topic(t, alpha)
	storedAt := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, alpha).Time
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	t.Cleanup(p.Close)
	requireOwed(t, "at the acquisition", p, src, w.notifications, storedAt)

	ctx, cancel := context.WithCancel(testnats.Context(t))
	ran := make(chan error, 1)
	go func() { ran <- p.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	testwait.Until(t, "a read after the acquisition to find nothing owed", func() (scan.OwedRead, bool) {
		read, _ := p.LastOwedRead()
		return read, read.Outcome == scan.OwedNothing
	})
}

// requireOwed fails the test unless p's last read, answered, found src owed under streamID at
// storedAt, and the lag is now less storedAt.
func requireOwed(t *testing.T, what string, p *scan.Partition, src uint64, streamID string, storedAt time.Time) {
	t.Helper()
	read, ok := p.LastOwedRead()
	if !ok || read.Outcome != scan.OwedSource || read.Answered != scan.OwedSource || read.Seq != src || read.StreamID != streamID || !read.StoredAt.Equal(storedAt) {
		t.Fatalf("%s: LastOwedRead = %+v, %t; want the source %d of %s stored at %v owed, true", what, read, ok, src, streamID, storedAt)
	}
	now := time.Now()
	if lag, exported := read.Lag(now); !exported || lag != now.Sub(storedAt) {
		t.Fatalf("%s: the lag is %v, exported %t; want %v", what, lag, exported, now.Sub(storedAt))
	}
}

// requireNothingOwed reads p's oldest owed source and fails the test unless the read finds nothing
// owed, keeps the owed source src stored at storedAt, and gives a lag of 0; it answers the read.
func requireNothingOwed(t *testing.T, what string, p *scan.Partition, src uint64, storedAt time.Time) scan.OwedRead {
	t.Helper()
	read, err := p.ReadOwedNow(testnats.Context(t))
	if err != nil {
		t.Fatalf("%s: ReadOwedNow: %v", what, err)
	}
	last, ok := p.LastOwedRead()
	if !ok || last != read || read.Outcome != scan.OwedNothing || read.Answered != scan.OwedNothing || read.Seq != src || !read.StoredAt.Equal(storedAt) {
		t.Fatalf("%s: ReadOwedNow = %+v and LastOwedRead = %+v, %t; want nothing owed with the source %d of %v kept, true", what, read, last, ok, src, storedAt)
	}
	if lag, exported := read.Lag(time.Now()); !exported || lag != 0 {
		t.Fatalf("%s: the lag is %v, exported %t; want 0", what, lag, exported)
	}
	return read
}

// requireUnknownAfterNothingOwed fails the test unless p's latest outcome is unknown, with no lag
// series, while its last answered outcome is nothing owed and the owed source src is kept.
func requireUnknownAfterNothingOwed(t *testing.T, what string, p *scan.Partition, src uint64) {
	t.Helper()
	read, ok := p.LastOwedRead()
	if !ok || read.Outcome != scan.OwedUnknown || read.Answered != scan.OwedNothing || read.Seq != src {
		t.Fatalf("%s: LastOwedRead = %+v, %t; want the outcome unknown, the last answered outcome nothing owed and the source %d kept, true", what, read, ok, src)
	}
	if lag, exported := read.Lag(time.Now()); exported {
		t.Fatalf("%s: the lag is %v, want no series", what, lag)
	}
}
