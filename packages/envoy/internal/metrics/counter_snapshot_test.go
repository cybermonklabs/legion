package metrics

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// floorState is one committed floor checkpoint as a test publishes it: every total derives from k,
// so a scrape whose values derive from two different k mixed two commits.
type floorState struct{ k uint64 }

// floorFamilies are the families a floor-shaped collector writes: two committed totals with fixed
// labels, a committed position and a committed time.
func floorFamilies() (passed, uncounted, frontier, written *SnapshotFamily) {
	durable := Label{Name: "durable", Values: []string{"delivery-events", "legion-go-wake"}}
	return NewSnapshotCounter("envoy_test_floor_passed_total", "Messages the test's floors passed", durable),
		NewSnapshotCounter("envoy_test_floor_uncounted_total", "Messages the test's floors could not count",
			durable, Label{Name: "reason", Values: []string{"unread", "bound"}}),
		NewSnapshotGauge("envoy_test_floor_frontier", "The test checkpoint's frontier"),
		NewSnapshotGauge("envoy_test_floor_written_timestamp_seconds", "When the test checkpoint was written")
}

// samples reads every sample line of body, by its series text.
func samples(body string) map[string]string {
	read := map[string]string{}
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, _ := strings.Cut(line, " ")
		read[series] = value
	}
	return read
}

// Concurrent publication of committed floor states and concurrent scrapes: every scrape shows one
// complete committed state, each of its samples derived from the same commit, and the collector's
// function ran once for each scrape. A scrape before the first commit writes each family's HELP
// and TYPE lines and no sample, not a made-up 0.
func TestASnapshotScrapeCannotMixTwoCommittedFloorStates(t *testing.T) {
	t.Parallel()
	r := New()
	passed, uncounted, frontier, written := floorFamilies()
	var (
		committed atomic.Pointer[floorState]
		collects  atomic.Int64
	)
	r.NewSnapshotCollector(func(s *SnapshotSamples) {
		collects.Add(1)
		state := committed.Load()
		if state == nil {
			return
		}
		s.Uint(passed, state.k, "delivery-events")
		s.Uint(passed, 2*state.k, "legion-go-wake")
		s.Uint(uncounted, 3*state.k, "delivery-events", "unread")
		s.Uint(uncounted, 4*state.k, "legion-go-wake", "bound")
		s.Uint(frontier, 5*state.k)
		s.Float(written, float64(state.k)+0.5)
	}, passed, uncounted, frontier, written)

	before := scrape(t, r)
	if read := samples(before); len(read) != 0 {
		t.Fatalf("a scrape before any commit wrote samples %v, want none:\n%s", read, before)
	}
	for _, name := range []string{passed.name, uncounted.name, frontier.name, written.name} {
		if !strings.Contains(before, "# TYPE "+name+" ") {
			t.Fatalf("a scrape before any commit wrote no TYPE line for %s:\n%s", name, before)
		}
	}

	// The publisher commits until the scrapers have made scrapesDuring scrapes between its
	// commits and have read at least two distinct commits, so the scrapes overlap commits whatever
	// the machine's speed, also where the publisher gets no CPU while the scrapers run.
	const scrapesDuring = 500
	const scrapers = 4
	var (
		wg       sync.WaitGroup
		done     atomic.Bool
		scrapes  atomic.Int64
		last     atomic.Uint64
		seen     sync.Map
		distinct atomic.Int64
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer done.Store(true)
		for k := uint64(1); k == 1 || scrapes.Load() < scrapesDuring || distinct.Load() < 2; k++ {
			committed.Store(&floorState{k: k})
			last.Store(k)
		}
	}()
	// A scraper that finds a failure records the first and goes on scraping, so the publisher still
	// sees its count of scrapes and ends.
	var failure atomic.Pointer[string]
	fail := func(text string) { failure.CompareAndSwap(nil, &text) }
	for range scrapers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !done.Load() {
				body := scrape(t, r)
				scrapes.Add(1)
				read := samples(body)
				if len(read) == 0 {
					continue
				}
				k, err := strconv.ParseUint(read[`envoy_test_floor_passed_total{durable="delivery-events"}`], 10, 64)
				if err != nil {
					fail(fmt.Sprintf("a scrape wrote no committed passed total: %v\n%s", err, body))
					continue
				}
				if _, loaded := seen.LoadOrStore(k, true); !loaded {
					distinct.Add(1)
				}
				want := map[string]string{
					`envoy_test_floor_passed_total{durable="delivery-events"}`:                    strconv.FormatUint(k, 10),
					`envoy_test_floor_passed_total{durable="legion-go-wake"}`:                     strconv.FormatUint(2*k, 10),
					`envoy_test_floor_uncounted_total{durable="delivery-events",reason="unread"}`: strconv.FormatUint(3*k, 10),
					`envoy_test_floor_uncounted_total{durable="legion-go-wake",reason="bound"}`:   strconv.FormatUint(4*k, 10),
					`envoy_test_floor_frontier`:                                                   strconv.FormatUint(5*k, 10),
					`envoy_test_floor_written_timestamp_seconds`:                                  strconv.FormatFloat(float64(k)+0.5, 'g', -1, 64),
				}
				if fmt.Sprint(read) != fmt.Sprint(want) {
					fail(fmt.Sprintf("a scrape mixed committed states or wrote a series of none:\n%s\nwant the samples of commit %d: %v", body, k, want))
				}
			}
		}()
	}
	wg.Wait()
	if text := failure.Load(); text != nil {
		t.Fatal(*text)
	}
	commits := last.Load()
	if final := samples(scrape(t, r))[`envoy_test_floor_frontier`]; final != strconv.FormatUint(5*commits, 10) {
		t.Fatalf("the scrape after the last commit read frontier %q, want the last commit's %d", final, 5*commits)
	}
	t.Logf("%d scrapes during %d commits read %d distinct commits", scrapes.Load(), commits, distinct.Load())
	if distinct.Load() < 2 {
		t.Fatalf("the scrapes read %d distinct commits, want scrapes that overlapped several", distinct.Load())
	}
	// Each scrape, the four concurrent ones, the one before any commit and the last, called the
	// collector's function once.
	if got, want := collects.Load(), scrapes.Load()+2; got != want {
		t.Fatalf("the collector's function ran %d times for %d scrapes, want once each", got, want)
	}
}

// A count is written exactly as the uint64 the state holds, past 2^53 included, never rounded
// through a float64; two values outside a label's list add up under Other, and a sum past the
// largest uint64 stays at the largest. A series the function did not set writes no sample. A Text
// that names one family writes that family alone from one call, and a Text that names none of a
// collector's families does not call its function.
func TestASnapshotCollectorWritesExactCountsAndNoSeriesItWasNotGiven(t *testing.T) {
	t.Parallel()
	r := New()
	totals := NewSnapshotCounter("envoy_test_totals_total", "Totals the test commits",
		Label{Name: "durable", Values: []string{"delivery-events", "legion-go-wake"}})
	baseline := NewSnapshotGauge("envoy_test_baseline_sequence", "The test's baseline sequence")
	var collects atomic.Int64
	const exact = uint64(1)<<63 + 1
	r.NewSnapshotCollector(func(s *SnapshotSamples) {
		collects.Add(1)
		s.Uint(totals, exact, "delivery-events")
		s.Uint(totals, 2, "ossv-find-builder")
		s.Uint(totals, 3, "a-durable-outside-the-list")
		s.Uint(totals, math.MaxUint64-1, "legion-go-wake")
		s.Uint(totals, 5, "legion-go-wake")
		s.Uint(baseline, 0)
	}, totals, baseline)
	r.NewCounter("envoy_test_other_total", "A metric of no collector").Inc()

	want := "# HELP envoy_test_totals_total Totals the test commits\n" +
		"# TYPE envoy_test_totals_total counter\n" +
		`envoy_test_totals_total{durable="delivery-events"} 9223372036854775809` + "\n" +
		`envoy_test_totals_total{durable="legion-go-wake"} 18446744073709551615` + "\n" +
		`envoy_test_totals_total{durable="other"} 5` + "\n"
	if got := string(r.Text("envoy_test_totals_total")); got != want {
		t.Fatalf("the text of the totals reads\n%s\nwant\n%s", got, want)
	}
	if n := collects.Load(); n != 1 {
		t.Fatalf("the text of one family called the collector %d times, want once", n)
	}
	if got := string(r.Text("envoy_test_other_total")); strings.Contains(got, "envoy_test_totals_total") || strings.Contains(got, "envoy_test_baseline_sequence") {
		t.Fatalf("the text of another metric wrote the collector's families:\n%s", got)
	}
	if n := collects.Load(); n != 1 {
		t.Fatalf("the text of no family of the collector called it, %d calls in all, want the first one alone", n)
	}
	if got := samples(scrape(t, r))["envoy_test_baseline_sequence"]; got != "0" {
		t.Fatalf("the baseline the function set at 0 reads %q, want the committed 0 written", got)
	}
}

// Registry.Series lists each family of a snapshot collector, in the order the collector names
// them, with its type and its fixed labels, Other in each list, and calls no collector's function.
// A family registered by a second collector panics, since its samples would come from two states.
func TestASnapshotCollectorsFamiliesAreListedWithTheirFixedLabels(t *testing.T) {
	t.Parallel()
	r := New()
	passed, uncounted, frontier, written := floorFamilies()
	called := false
	r.NewSnapshotCollector(func(*SnapshotSamples) { called = true }, passed, uncounted, frontier, written)
	want := []Series{
		{Name: "envoy_test_floor_passed_total", Type: "counter", Labels: []Label{{Name: "durable", Values: []string{"delivery-events", "legion-go-wake", Other}}}, Fixed: true},
		{Name: "envoy_test_floor_uncounted_total", Type: "counter", Labels: []Label{
			{Name: "durable", Values: []string{"delivery-events", "legion-go-wake", Other}},
			{Name: "reason", Values: []string{"unread", "bound", Other}},
		}, Fixed: true},
		{Name: "envoy_test_floor_frontier", Type: "gauge", Labels: []Label{}, Fixed: true},
		{Name: "envoy_test_floor_written_timestamp_seconds", Type: "gauge", Labels: []Label{}, Fixed: true},
	}
	if got := r.Series(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Series() = %+v, want %+v", got, want)
	}
	if called {
		t.Fatal("Series() called the collector's function")
	}
	listed := r.Series()
	listed[0].Labels[0].Values[0] = "changed"
	if again := r.Series(); !slices.Equal(again[0].Labels[0].Values, want[0].Labels[0].Values) {
		t.Fatalf("a change to a listed label reached the registry: %v", again[0].Labels[0].Values)
	}

	defer func() {
		if recover() == nil {
			t.Fatal("a family registered by a second collector did not panic")
		}
	}()
	New().NewSnapshotCollector(func(*SnapshotSamples) {}, frontier)
}

// A sparse snapshot counter keeps no series of its own: its fixed lists may cross into more
// combinations than a program could serve, so the family builds no table of them, and a scrape
// writes only the combinations the collector's function set in that scrape, in the order of their
// label text, beside the dense families of the same collector. A value outside its label's list
// counts as that label's Other, two such values adding up there, and a scrape before any count
// writes the family's HELP and TYPE lines and no sample. Registry.Series lists the family with its
// fixed lists, Other in each, as a fixed metric.
func TestASparseSnapshotCounterWritesOnlyTheCombinationsItWasGiven(t *testing.T) {
	t.Parallel()
	many := func(name string, n int) Label {
		values := make([]string, n)
		for i := range values {
			values[i] = fmt.Sprintf("%s%03d", name, i)
		}
		return Label{Name: name, Values: values}
	}
	family, code := many("family", 40), many("code", 240)
	origin := Label{Name: "origin", Values: []string{"sdk", "raw"}}
	requests := NewSparseSnapshotCounter("envoy_test_requests_total", "Requests the test counts", family, origin, code)
	if kept := len(requests.set.values) + len(requests.set.formatted) + len(requests.set.order); kept != 0 {
		t.Fatalf("the sparse counter kept %d entries for the combinations of its lists, want none", kept)
	}
	valid := NewSnapshotGauge("envoy_test_valid", "Whether the test's cut is valid")
	r := New()
	var counted atomic.Bool
	r.NewSnapshotCollector(func(s *SnapshotSamples) {
		s.Uint(valid, 1)
		if !counted.Load() {
			return
		}
		s.Uint(requests, 7, "family039", "raw", "code000")
		s.Uint(requests, 3, "family001", "sdk", "code239")
		s.Uint(requests, 1, "family001", "an-origin-outside-the-list", "code-outside-the-list")
		s.Uint(requests, 2, "family001", "another-origin", "code-outside-too")
		s.Uint(requests, 5, "family001", "raw", "code010")
	}, requests, valid)

	before := "# HELP envoy_test_requests_total Requests the test counts\n" +
		"# TYPE envoy_test_requests_total counter\n"
	if got := string(r.Text("envoy_test_requests_total")); got != before {
		t.Fatalf("the text before any count reads\n%s\nwant\n%s", got, before)
	}
	counted.Store(true)
	want := before +
		`envoy_test_requests_total{family="family001",origin="other",code="other"} 3` + "\n" +
		`envoy_test_requests_total{family="family001",origin="raw",code="code010"} 5` + "\n" +
		`envoy_test_requests_total{family="family001",origin="sdk",code="code239"} 3` + "\n" +
		`envoy_test_requests_total{family="family039",origin="raw",code="code000"} 7` + "\n"
	if got := string(r.Text("envoy_test_requests_total")); got != want {
		t.Fatalf("the text of the counted combinations reads\n%s\nwant\n%s", got, want)
	}
	if got := samples(scrape(t, r)); len(got) != 5 || got["envoy_test_valid"] != "1" {
		t.Fatalf("the scrape wrote the samples %v, want the four counted combinations and the gauge", got)
	}

	withOther := func(l Label) Label { return Label{Name: l.Name, Values: append(slices.Clone(l.Values), Other)} }
	wantSeries := []Series{
		{Name: "envoy_test_requests_total", Type: "counter", Labels: []Label{withOther(family), withOther(origin), withOther(code)}, Fixed: true},
		{Name: "envoy_test_valid", Type: "gauge", Labels: []Label{}, Fixed: true},
	}
	if got := r.Series(); fmt.Sprint(got) != fmt.Sprint(wantSeries) {
		t.Fatalf("Series() = %+v, want %+v", got, wantSeries)
	}
}
