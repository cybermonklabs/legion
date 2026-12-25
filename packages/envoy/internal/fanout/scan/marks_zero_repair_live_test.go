//go:build natslive

package scan_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The repair report's times in these tests: the restored-record window, partition 0's poll of the
// counts, and a re-wake interval of more than twice the poll. The window moves on the AheadClock;
// the poll runs on the wall clock, so each wait for the sum lasts up to one poll.
const (
	repairWindow = time.Hour
	repairPoll   = 10 * time.Second
	repairRewake = 10 * time.Minute
)

// repairMarks is the marks loop's configuration of a repair test on clk.
func (w *zeroWorld) repairMarks(t *testing.T, setting bool) *scan.MarksLoopConfig {
	t.Helper()
	cfg := w.marks(t, setting)
	cfg.RestoredRecordWindow, cfg.RepairReportPoll, cfg.RewakeInterval = repairWindow, repairPoll, repairRewake
	return cfg
}

// repairConfig is holder's configuration of a repair test on clk.
func (w *zeroWorld) repairConfig(t *testing.T, holder string, setting bool, clk *fanouttest.AheadClock) scan.Config {
	t.Helper()
	cfg := w.marksConfig(holder, w.repairMarks(t, setting))
	cfg.Clock = clk
	return cfg
}

// plantStanding plants a standing record of sid at n and its equal copy.
func (w *zeroWorld) plantStanding(t *testing.T, sid string, n uint64) {
	t.Helper()
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, recordValue(t, sid, n))
	w.plantFanout(t, native.MarkCopyKeyPrefix+sid, copyValue(t, sid, n))
}

// repairCount is partition's marks-repair.<partition>, false where it holds none.
func (w *zeroWorld) repairCount(t *testing.T, partition uint32) (native.MarksRepairPartition, bool) {
	t.Helper()
	data, _, ok := w.key(t, native.FanoutBucket, native.MarksRepairKeyPrefix+listenerwire.PartitionToken(partition))
	if !ok {
		return native.MarksRepairPartition{}, false
	}
	v, err := native.DecodeMarksRepairPartition(data)
	if err != nil {
		t.Fatalf("decode marks-repair.%d: %v", partition, err)
	}
	return v, true
}

// awaitRepairCount waits until partition's count names identity, with its window closed where
// closed, and returns it.
func (w *zeroWorld) awaitRepairCount(t *testing.T, partition uint32, identity string, closed bool) native.MarksRepairPartition {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("marks-repair.%d naming %s, closed %t", partition, identity, closed), func() (native.MarksRepairPartition, bool) {
		v, ok := w.repairCount(t, partition)
		return v, ok && v.MarksStreamID == identity && (v.Untouched != nil) == closed
	})
}

// repairSum is marks-repair, false where it holds none.
func (w *zeroWorld) repairSum(t *testing.T) (native.MarksRepair, bool) {
	t.Helper()
	data, _, ok := w.key(t, native.FanoutBucket, native.MarksRepairKey)
	if !ok {
		return native.MarksRepair{}, false
	}
	v, err := native.DecodeMarksRepair(data)
	if err != nil {
		t.Fatalf("decode marks-repair: %v", err)
	}
	return v, true
}

// restoreMarks restores envoy_session_marks from snap under the writer hold on each of runs'
// proxies, lifts it, and answers the new identity.
func (w *zeroWorld) restoreMarks(t *testing.T, snap fanouttest.BucketSnapshot, runs ...*running) string {
	t.Helper()
	var proxies []*testnats.Proxy
	for _, r := range runs {
		proxies = append(proxies, r.proxy)
	}
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: proxies}).Lift()
	return w.streamIdentity(t, "KV_"+native.MarksBucket)
}

func TestTheRepairReportSumsEachPartitionsCounts(t *testing.T) {
	t.Parallel()

	t.Run("partition 0's replica set off: counts, wake and a sum within one poll of the last close", func(t *testing.T) {
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		w.plantStanding(t, w.sessionIn(t, "ses_restored_a", 0), 1)
		w.plantStanding(t, w.sessionIn(t, "ses_restored_b", 1), 1)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		clk := fanouttest.Ahead()
		zero := w.start(t, 0, w.repairConfig(t, "replica-off", false, clk), 0, nil)
		var held *testnats.Withheld
		one := w.start(t, 1, w.repairConfig(t, "replica-on", true, clk), 1, func(p *testnats.Proxy) {
			held = p.Withhold(fanouttest.MessageGet("KV_"+native.FanoutBucket), fanouttest.LastRead("$KV."+native.FanoutBucket+".owner.0"))
		})
		identity := w.restoreMarks(t, snap, zero, one)
		w.awaitRestoreWakes(t, "the repair's restore wake from the replica set off", bucketWakeID(w.wake, native.MarksBucket, identity))
		first := w.awaitRepairCount(t, 0, identity, false)
		if first.Restored != 1 {
			t.Fatalf("partition 0's count %+v, want restored 1", first)
		}
		clk.Advance(30 * time.Second)
		held.Release()
		second := w.awaitRepairCount(t, 1, identity, false)
		if second.Restored != 1 || !second.WindowStart.After(first.WindowStart) {
			t.Fatalf("partition 1's count %+v beside partition 0's %+v, want restored 1 and a later window", second, first)
		}
		clk.Advance(repairWindow - 30*time.Second)
		w.awaitRepairCount(t, 0, identity, true)
		requireNever(t, 1500*time.Millisecond, "marks-repair before every window closed", func() (string, bool) {
			v, ok := w.repairSum(t)
			return fmt.Sprintf("%+v", v), ok && v.MarksStreamID == identity
		})
		clk.Advance(second.WindowStart.Add(repairWindow).Sub(clk.Now()) + time.Second)
		w.awaitRepairCount(t, 1, identity, true)
		clk.Advance(repairPoll)
		sum := testwait.Until(t, "marks-repair summing both partitions", func() (native.MarksRepair, bool) {
			v, ok := w.repairSum(t)
			return v, ok && v.MarksStreamID == identity
		})
		if sum.Restored != 2 || sum.Untouched != 2 {
			t.Fatalf("marks-repair is %+v, want restored 2 and untouched 2", sum)
		}
		if late := sum.ClosedAt.Sub(second.WindowStart.Add(repairWindow)); late > repairPoll+5*time.Second {
			t.Fatalf("marks-repair closed %v after the last window's close, want within one poll of %v", late, repairPoll)
		}
	})
}

func TestTheRepairReportSumsEachPartitionsCountsAcrossATakeover(t *testing.T) {
	t.Parallel()
	t.Run("a takeover midway through a window closes the same window", func(t *testing.T) {
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK, store: fanouttest.Options{LivenessAge: 3 * time.Second}})
		touched, kept := w.sessionIn(t, "ses_touched", 1), w.sessionIn(t, "ses_kept", 1)
		w.plantStanding(t, touched, 1)
		w.plantStanding(t, kept, 1)
		w.owned(t, touched, ctxN(1), 0)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		clk := fanouttest.Ahead()
		zero := w.start(t, 0, w.repairConfig(t, "replica-0", true, clk), 0, nil)
		one := w.start(t, 1, w.repairConfig(t, "replica-1", true, clk), 1, nil)
		identity := w.restoreMarks(t, snap, zero, one)
		before := w.awaitRepairCount(t, 1, identity, false)
		w.awaitRepairCount(t, 0, identity, false)
		clk.Advance(repairWindow / 2)
		one.crash()
		w.start(t, 2, w.repairConfig(t, "replica-2", true, clk), 1, nil)
		if answer := w.markAnswered(t, touched, 0, 2); answer.Applied == nil {
			t.Fatalf("the owner's touch of %s is answered %+v, want applied", touched, answer)
		}
		requireNever(t, 1500*time.Millisecond, "the new owner closed or restarted the window at the takeover", func() (string, bool) {
			v, _ := w.repairCount(t, 1)
			return fmt.Sprintf("%+v", v), v.Untouched != nil || !v.WindowStart.Equal(before.WindowStart)
		})
		clk.Advance(before.WindowStart.Add(repairWindow).Sub(clk.Now()) + time.Second)
		after := w.awaitRepairCount(t, 1, identity, true)
		if *after.Untouched != 1 || !after.WindowStart.Equal(before.WindowStart) || after.Restored != 2 {
			t.Fatalf("partition 1's count after the takeover is %+v (untouched %d), want the window of %v kept, restored 2 and untouched 1", after, *after.Untouched, before.WindowStart)
		}
		clk.Advance(repairPoll)
		sum := testwait.Until(t, "marks-repair once both windows closed", func() (string, bool) {
			v, ok := w.repairSum(t)
			zeroCount, _ := w.repairCount(t, 0)
			oneCount, _ := w.repairCount(t, 1)
			return fmt.Sprintf("%+v beside marks-repair.0 %+v and marks-repair.1 %+v", v, zeroCount, oneCount), ok && v.MarksStreamID == identity
		})
		_ = sum
		got, _ := w.repairSum(t)
		if got.Restored != 2 || got.Untouched != 1 {
			t.Fatalf("marks-repair is %+v, want restored 2 and untouched 1", got)
		}
	})
}

func TestTheRepairReportSumsEachPartitionsCountsOfAnEmptyRepair(t *testing.T) {
	t.Parallel()
	t.Run("an empty repair before any flag is on reports zero from each settle", func(t *testing.T) {
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, object: http.StatusOK, store: fanouttest.Options{LivenessAge: 3 * time.Second}})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		clk := fanouttest.Ahead()
		zero := w.start(t, 0, w.repairConfig(t, "replica-0", false, clk), 0, nil)
		one := w.start(t, 1, w.repairConfig(t, "replica-1", false, clk), 1, nil)
		w.requireNeverOnSettle(t, 0)
		identity := w.restoreMarks(t, snap, zero, one)
		counts := []native.MarksRepairPartition{w.awaitRepairCount(t, 0, identity, false), w.awaitRepairCount(t, 1, identity, false)}
		one.crash()
		w.start(t, 2, w.repairConfig(t, "replica-2", false, clk), 1, nil)
		requireNever(t, 1500*time.Millisecond, "the takeover moved the empty repair's window", func() (string, bool) {
			v, _ := w.repairCount(t, 1)
			return fmt.Sprintf("%+v", v), !v.WindowStart.Equal(counts[1].WindowStart)
		})
		last := counts[0].WindowStart
		if counts[1].WindowStart.After(last) {
			last = counts[1].WindowStart
		}
		clk.Advance(last.Add(repairWindow).Sub(clk.Now()) + time.Second)
		sum := testwait.Until(t, "the empty repair's marks-repair", func() (native.MarksRepair, bool) {
			v, ok := w.repairSum(t)
			return v, ok && v.MarksStreamID == identity
		})
		if sum.Restored != 0 || sum.Untouched != 0 || sum.ClosedAt.Sub(last.Add(repairWindow)) > repairPoll+5*time.Second {
			t.Fatalf("the empty repair's marks-repair is %+v, want zero counts within one poll of %v", sum, last.Add(repairWindow))
		}
		if _, ok := w.wakeKey(t); ok {
			t.Fatalf("the empty repair created wake-key")
		}
		if ids := w.restoreWakesOn(t, nativeaccounts.RigOwner); len(ids) != 0 {
			t.Fatalf("the empty repair stored the restore wakes %v, want none", ids)
		}
		if !slices.Contains(w.markFamilyKeys(t), native.MarksRepairKey) {
			t.Fatalf("marks-repair is not among envoy_fanout's keys")
		}
	})
}
