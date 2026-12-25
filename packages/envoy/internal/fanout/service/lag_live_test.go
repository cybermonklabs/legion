//go:build natslive

package service_test

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThePartitionLagGaugeReadsEachPartitionsOldestOwedSource is case (1) of the gauge case of
// fanout-v-ops-replay. In a partition that no session holds, the test stores a source while the
// partition's owner is stopped, starts the owner 3 seconds later, and has the proxy hold back the
// partition reader's pulls for 3 seconds from the acquisition. From the acquisition the partition's
// lag gauge, envoy_fanout_partition_lag_seconds{partition="0"} and no other series, reads now less
// the source's stored time, and keeps reading it once the checkpoint passes the source, until the
// owner's next lag read, whose timer alone runs on a fake clock at one minute: once the test
// advances that clock by one minute, the gauge reads 0 within a second. Each reading is reached
// within 5 seconds of the step before it, unless the step names its own bound, and holds, within a
// second of its value, on every read over 2 seconds; each value takes now from real time at the
// read. Once the replica drains, it exports no lag series.
// Later authority passes stay outside the observation so their new sources cannot make the
// quiet stream owe work again.
func TestThePartitionLagGaugeReadsEachPartitionsOldestOwedSource(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	const subject = "notifications.team.alpha"
	src := w.store(t, subject)
	storedAt := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, subject).Time
	identity := notificationsIdentity(t, w)
	testwait.Span(t, 3*time.Second, "the owner starts at least 3 seconds after the source is stored, so a lag measured from another time than the source's stored time is at least that far off")

	lagClock := clocktest.New(time.Now())
	opts := w.options("replica-a")
	opts.LagClock = lagClock
	opts.CheckpointEvery = 250 * time.Millisecond
	opts.AuthorityPassEvery = time.Hour
	var held *testnats.Withheld
	r := w.startWith(t, 0, opts, func(proxy *testnats.Proxy) {
		held = proxy.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+scan.Durable(0), "")
	})
	w.awaitOwned(t, r, "the replica to run partition 0")
	acquired := time.Now()
	sinceStored := func(now time.Time) float64 { return now.Sub(storedAt).Seconds() }
	r.requireLag(t, "from the acquisition while the source's delivery is held back", 5*time.Second, sinceStored)
	if read, ok := r.LastOwedRead(0); !ok || read.Outcome != scan.OwedSource || read.Seq != src || read.StreamID != identity {
		t.Fatalf("LastOwedRead(0) = %+v, %t; want the source %d of %s owed, true", read, ok, src, identity)
	}
	if rest := 3*time.Second - time.Since(acquired); rest > 0 {
		testwait.Span(t, rest, "the proxy holds the source's delivery back at least 3 seconds from the acquisition")
	}
	testwait.Receive(t, "the owner's first source pull to be held back after its initial authority pass", held.Held())
	tail := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, ">").Sequence
	held.Release()

	w.awaitCheckpoint(t, 0, tail)
	r.requireLag(t, "once the checkpoint passed the source, before the next one-minute read", 5*time.Second, sinceStored)
	lagClock.Advance(time.Minute)
	r.requireLag(t, "after the one-minute read that follows the checkpoint passing the source", time.Second, func(time.Time) float64 { return 0 })
	if read, ok := r.LastOwedRead(0); !ok || read.Outcome != scan.OwedNothing || read.NothingOwedStreamID != identity {
		t.Fatalf("LastOwedRead(0) after the one-minute read = %+v, %t; want nothing owed under %s, true", read, ok, identity)
	}
	if series := r.lagSeries(t); len(series) != 1 {
		t.Fatalf("the replica exports the lag series %v, want one, labelled partition=\"0\" alone", series)
	}

	if err := r.Drain(testnats.Context(t)); err != nil {
		t.Fatalf("drain the replica: %v", err)
	}
	if series := r.lagSeries(t); len(series) != 0 {
		t.Fatalf("the drained replica exports the lag series %v, want none of the partition it released", series)
	}
}

var lagLine = regexp.MustCompile(`(?m)^envoy_fanout_partition_lag_seconds\{(.*)\} (\S+)$`)

func (r *replica) lagSeries(t *testing.T) map[string]float64 {
	t.Helper()
	series := map[string]float64{}
	for _, m := range lagLine.FindAllStringSubmatch(r.metrics(t), -1) {
		value, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			t.Fatalf("the lag series {%s} has the value %q: %v", m[1], m[2], err)
		}
		series[m[1]] = value
	}
	return series
}

func (r *replica) lagWithin(t *testing.T, want func(now time.Time) float64) (string, bool) {
	t.Helper()
	before := time.Now()
	lag, ok := r.lagSeries(t)[`partition="0"`]
	after := time.Now()
	low, high := want(before)-1, want(after)+1
	reading := fmt.Sprintf("partition 0's lag %v, %t; want %.3f to %.3f", lag, ok, low, high)
	return reading, ok && lag >= low && lag <= high
}

func (r *replica) requireLag(t *testing.T, what string, reach time.Duration, want func(now time.Time) float64) {
	t.Helper()
	began := time.Now()
	testwait.Until(t, "partition 0's lag "+what, func() (string, bool) { return r.lagWithin(t, want) })
	if took := time.Since(began); took > reach {
		t.Fatalf("partition 0's lag %s took %s to reach its value, past %s", what, took, reach)
	}
	for held := time.Now(); time.Since(held) < 2*time.Second; testwait.Pause(200 * time.Millisecond) {
		if reading, ok := r.lagWithin(t, want); !ok {
			t.Fatalf("partition 0's lag %s did not hold: %s", what, reading)
		}
	}
}

func notificationsIdentity(t *testing.T, w *world) string {
	t.Helper()
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	return s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
}
