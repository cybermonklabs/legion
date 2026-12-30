//go:build testhooks

package delivery_test

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type hubSeriesReading struct {
	count   int64
	sum     float64
	buckets map[string]int64
}

func readHubSeries(t *testing.T, registry *metrics.Registry, name string) hubSeriesReading {
	t.Helper()
	read := hubSeriesReading{buckets: map[string]int64{}}
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 || strings.HasPrefix(line, "#") {
			continue
		}
		series, value := line[:cut], line[cut+1:]
		switch {
		case strings.HasPrefix(series, name+"_bucket{"):
			bound := series[strings.Index(series, `le="`)+4 : len(series)-2]
			read.buckets[bound], _ = strconv.ParseInt(value, 10, 64)
		case series == name+"_count":
			read.count, _ = strconv.ParseInt(value, 10, 64)
		case series == name+"_sum":
			read.sum, _ = strconv.ParseFloat(value, 64)
		}
	}
	return read
}

// The hub observes each recompute of a view twice: at its start, how long the view's first dirty
// mark had waited, on the hub's clock; and at its end, how long the recompute took, on the same
// clock. A merge marks the timeline view at T0, the clock moves 1.5 s before the recompute starts
// and 0.4 s while it reads, so that recompute adds exactly 1.5 s to the dirty age (in the bucket
// above 1 s and at most 2 s) and 0.4 s to the recompute time (above 0.3 s, at most 0.5 s); and the
// two series hold one observation for each recompute the hub began, with the buckets that hold
// the limits 0.3, 1 and 3 s.
func TestTheHubObservesTheDirtyAgeAndTheRecomputeTimeOfEachRecompute(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	reading, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var hold atomic.Bool
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		hub.Series = core.RegisterDeliveryHubSeries(registry)
		observe := *core.DeliveryHubObserveForTest(hub)
		*core.DeliveryHubObserveForTest(hub) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseChangeForTest && hold.CompareAndSwap(true, false) {
				close(reading)
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "p")
	rig.SettlePastQuiet(t)

	dirtyBefore := readHubSeries(t, registry, core.DeliveryViewDirtyAgeMetric)
	recomputeBefore := readHubSeries(t, registry, core.DeliveryViewRecomputeMetric)
	start := rig.Mark()
	hold.Store(true)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	core.DeliveryHubCatchUpNowFuncForTest(rig.Hub)()
	rig.Clock.Advance(1500 * time.Millisecond)
	testwait.Receive(t, "the merge's recompute, held between its read and its answer", reading)
	rig.Clock.Advance(400 * time.Millisecond)
	releaseOnce()
	conn.Delta(t, "p")
	rig.WaitFor(t, start, "the merge's recompute to end", func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteCauseForTest(&note) == core.DeliveryCauseChangeForTest
	})

	dirty := readHubSeries(t, registry, core.DeliveryViewDirtyAgeMetric)
	recompute := readHubSeries(t, registry, core.DeliveryViewRecomputeMetric)
	for _, c := range []struct {
		name           string
		before, after  hubSeriesReading
		value          float64
		below, atOrUp  string
		boundsExpected []float64
	}{
		{core.DeliveryViewDirtyAgeMetric, dirtyBefore, dirty, 1.5, "1", "2", []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30}},
		{core.DeliveryViewRecomputeMetric, recomputeBefore, recompute, 0.4, "0.3", "0.5", []float64{0.01, 0.025, 0.05, 0.1, 0.3, 0.5, 1, 2.5, 5}},
	} {
		if n := c.after.count - c.before.count; n != 1 {
			t.Errorf("%s gained %d observations from the merge's recompute, want 1", c.name, n)
		}
		if got := c.after.sum - c.before.sum; math.Abs(got-c.value) > 1e-9 {
			t.Errorf("%s's sum grew by %g s, want %g s on the hub's clock", c.name, got, c.value)
		}
		if n := c.after.buckets[c.below] - c.before.buckets[c.below]; n != 0 {
			t.Errorf("%s's bucket le=%s gained %d, want 0 for a %g s observation", c.name, c.below, n, c.value)
		}
		if n := c.after.buckets[c.atOrUp] - c.before.buckets[c.atOrUp]; n != 1 {
			t.Errorf("%s's bucket le=%s gained %d, want 1 for a %g s observation", c.name, c.atOrUp, n, c.value)
		}
		want := []string{"+Inf"}
		for _, b := range c.boundsExpected {
			want = append(want, strconv.FormatFloat(b, 'g', -1, 64))
		}
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(c.after.buckets)); !slices.Equal(got, want) {
			t.Errorf("%s's bounds are %v, want %v", c.name, got, want)
		}
	}
	recomputes := int64(rig.Count(0, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteCauseForTest(&note) != core.DeliveryCauseExpiryForTest
	}))
	if dirty.count != recomputes || recompute.count != recomputes {
		t.Errorf("the series hold %d dirty ages and %d recompute times, want one each for the %d recomputes the hub ran", dirty.count, recompute.count, recomputes)
	}
}
