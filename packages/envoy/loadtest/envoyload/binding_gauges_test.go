package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
)

// The contract capture's tagged listener whose binding reads and metric clock the capture kept, and
// its machine (capture_contract_test.go, contractListeners).
const (
	capturedGaugeInstance = "api-a"
	capturedGaugeMachine  = "contract-api"
)

// capturedEvents is the listener's control event stream the capture kept at rel, and when it was
// read.
func capturedEvents(t *testing.T, rel string) ([]listenertest.Event, time.Time) {
	t.Helper()
	var call struct {
		Body      string    `json:"body"`
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+rel), &call); err != nil {
		t.Fatal(err)
	}
	var events struct {
		Events []listenertest.Event `json:"events"`
	}
	if err := json.Unmarshal([]byte(call.Body), &events); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return events.Events, call.StartedAt
}

// capturedEvent is the event of kind with the binding result result in events.
func capturedEvent(t *testing.T, events []listenertest.Event, kind, result string) listenertest.Event {
	t.Helper()
	for _, e := range events {
		if e.Kind == kind && e.Binding != nil && e.Binding.Result == result {
			return e
		}
	}
	t.Fatalf("no %s event with the result %q", kind, result)
	return listenertest.Event{}
}

// capturedGaugeBody is the /metrics answer the capture kept at prefix, with its scrape's host
// brackets.
func capturedGaugeBody(t *testing.T, prefix string) ([]byte, time.Time, time.Time) {
	t.Helper()
	var cut struct {
		HostBefore time.Time `json:"host_before"`
		HostAfter  time.Time `json:"host_after"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+prefix+".cut.json"), &cut); err != nil {
		t.Fatal(err)
	}
	return capturedFixture(t, contractDir+prefix+".prom"), cut.HostBefore, cut.HostAfter
}

// cutLine is the served API cut time's sample line.
var cutLine = regexp.MustCompile(`(?m)^` + bus.JetStreamAPICutTimestampMetric + ` .*$`)

// gaugeScrapeAt is instance's scrape of body from started to completed. retime, for a derived
// scrape the test places in time, serves the API cut time at the middle of that bracket, an exact
// change of the one line.
func gaugeScrapeAt(t *testing.T, instance string, body []byte, started, completed time.Time, retime bool) GaugeScrape {
	t.Helper()
	if retime {
		mid := started.Add(completed.Sub(started) / 2)
		body = cutLine.ReplaceAll(body, fmt.Appendf(nil, "%s %v", bus.JetStreamAPICutTimestampMetric, float64(mid.UnixNano())/1e9))
	}
	s, err := ObserveGaugeScrape(instance, body, started, completed)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// servingLines are the lines of the two contribution series the first captured scrape serves: its
// one live session and no role.
func servingLines(t *testing.T) string {
	t.Helper()
	body, _, _ := capturedGaugeBody(t, "binding-read-settled/metrics")
	var lines []string
	for line := range strings.SplitSeq(string(body), "\n") {
		if strings.HasPrefix(line, liveSessionsSeries+"{") || strings.HasPrefix(line, rolesHeldSeries+" ") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("the first captured scrape serves %v, not one live session line and one role line", lines)
	}
	return strings.Join(lines, "\n") + "\n"
}

// gaugeRun is the freshness case driver's own recording steps (binding_gauge_cases.go) over the
// captured evidence: a gaugeCase whose scrapes are given one at a time and whose host clock the
// test sets.
type gaugeRun struct {
	g   *gaugeCase
	now time.Time
	t   *testing.T
}

func newGaugeRun(t *testing.T) *gaugeRun {
	r := &gaugeRun{t: t}
	r.g = &gaugeCase{GaugeCaseRun: &GaugeCaseRun{A: ReplicaProcess{MachineID: capturedGaugeMachine, InstanceID: capturedGaugeInstance},
		Sessions: 1, Roles: 0, Now: func() time.Time { return r.now }}, procs: map[string]*BindingGaugeProcess{}}
	return r
}

// scrape records s as a scrape of its instance, as the case's scrape step does.
func (r *gaugeRun) scrape(s GaugeScrape) {
	r.t.Helper()
	r.g.Scrape = func(context.Context, string) (GaugeScrape, error) { return s, nil }
	if _, err := r.g.scrape(context.Background(), s.InstanceID); err != nil {
		r.t.Fatal(err)
	}
}

// expect records instance's expected contribution at at.
func (r *gaugeRun) expect(instance string, contributes bool, at time.Time) {
	r.now = at
	r.g.expect(instance, contributes)
}

// comparison is the processes recorded so far as comparison.binding_gauges, each logging only
// relaying=true.
func (r *gaugeRun) comparison() BindingGaugeComparison {
	c := BindingGaugeComparison{Verdict: RowPass}
	for _, instance := range []string{capturedGaugeInstance, capturedGaugeInstance + "2"} {
		if p, ok := r.g.procs[instance]; ok {
			p.Unchanged.NoRelayingFalse = true
			c.Processes = append(c.Processes, *p)
		}
	}
	return c
}

// capturedExpiry is G2's evidence on the contract capture's tagged listener, recorded by the
// freshness case driver's steps: its positive binding read; its scrape serving its one live session
// and no role, where it contributes; the probe's nil return and the failed read after its durable's
// delete, which refresh nothing; its metric clock moved 91 s past the read's start; and its scrape
// after that move, where it contributes nothing. second, where not nil, is a derived row's exact
// change of the second scrape's body.
func capturedExpiry(t *testing.T, second func(string) string) (*gaugeRun, *BindingGaugeProcess, time.Time) {
	t.Helper()
	r := newGaugeRun(t)
	p := r.g.process(capturedGaugeInstance, capturedGaugeMachine)
	afterProbe1, probe1At := capturedEvents(t, "binding-read-settled/events-after-probe-1.json")
	afterProbe2, probe2At := capturedEvents(t, "binding-read-settled/events-after-probe-2.json")
	read := capturedEvent(t, afterProbe1, listenertest.EventBindingReadSettled, listenertest.BindingReadPositive).Binding
	capturedEvent(t, afterProbe2, listenertest.EventBindingReadSettled, listenertest.BindingReadFailed)
	p.PositiveEvidence = append(p.PositiveEvidence, BindingGaugeEvidence{Kind: "consumer_info_read", ReadStartedAt: read.Started, Generation: read.Generation, Subject: read.Subject,
		Report: new(capturedRef(t, "binding-read-settled/events-after-probe-1.json"))})
	p.SubscriptionSubject = read.Subject

	body, started, completed := capturedGaugeBody(t, "binding-read-settled/metrics")
	r.scrape(gaugeScrapeAt(t, capturedGaugeInstance, body, started, completed, false))
	r.expect(capturedGaugeInstance, true, completed)
	p.NoRefresh = append(p.NoRefresh, BindingGaugeNoRefresh{Kind: "nil_probe", At: probe1At}, BindingGaugeNoRefresh{Kind: "failed_read", At: probe2At})

	var move struct {
		Body    string    `json:"body"`
		EndedAt time.Time `json:"ended_at"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+"metric-clock/advance-91s.json"), &move); err != nil {
		t.Fatal(err)
	}
	var clock listenertest.Clock
	if err := json.Unmarshal([]byte(move.Body), &clock); err != nil {
		t.Fatal(err)
	}
	p.MetricClock = append(p.MetricClock, BindingGaugeClockMove{HostAt: move.EndedAt, MetricClockAt: clock.Now})
	r.expect(capturedGaugeInstance, false, move.EndedAt)
	body, started, completed = capturedGaugeBody(t, "metric-clock/metrics-after-advance")
	if second != nil {
		body = []byte(second(string(body)))
	}
	r.scrape(gaugeScrapeAt(t, capturedGaugeInstance, body, started, completed, false))
	return r, p, read.Started
}

// gaugeVerdicts is the verdict of traffic.binding-gauges and traffic.binding-freshness from the
// binding gauge readers of a record whose comparison holds c.
func gaugeVerdicts(t *testing.T, c BindingGaugeComparison) (ClauseVerdict, ClauseVerdict) {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-traffic"}, []string{"core", "counters"}, false)
	if err := c.Write(rec); err != nil {
		t.Fatal(err)
	}
	return readerVerdict(t, "traffic.binding-gauges", rec), readerVerdict(t, "traffic.binding-freshness", rec)
}

// requireGauges checks both clauses' statuses, "" for a clause the row does not judge.
func requireGauges(t *testing.T, name string, c BindingGaugeComparison, gauges, freshness ClauseStatus) {
	t.Helper()
	g, f := gaugeVerdicts(t, c)
	if gauges != "" && g.Status != gauges {
		t.Errorf("%s: traffic.binding-gauges reads %s (%s), want %s", name, g.Status, g.Detail, gauges)
	}
	if freshness != "" && f.Status != freshness {
		t.Errorf("%s: traffic.binding-freshness reads %s (%s), want %s", name, f.Status, f.Detail, freshness)
	}
}

// A contribution to the live-session and role gauges comes from positive binding evidence alone,
// judged on the contract capture's binding reads and metric clock: the listener contributes its one
// live session while its read is fresh and serves no sample at all once its metric clock passed 90
// s from the read's start, the probe's nil return and the failed read refreshing nothing; a sample
// of 0 is no absence; a nil-return refresh that still contributes at 90 s fails; the bound is
// measured from the read's start, never a later completion; an old generation's or old subject's
// read refreshes nothing; the metric clock changes neither delivery ownership nor the real API cut
// time or census baseline time; a second process of the machine that serves samples while the
// first contributes fails the gauges' clause alone; and the gauge rows count the fresh
// contributing processes, never every process of a machine.
func TestBindingGaugeContributionsUseOnlyPositiveEvidence(t *testing.T) {
	t.Parallel()
	const contributing = "envoy_live_sessions{plugin=\"\",plugin_version=\"\"} 1\nenvoy_roles_held 0\n"

	t.Run("the captured expiry: fresh evidence contributes, and at 90 s no sample", func(t *testing.T) {
		t.Parallel()
		r, p, start := capturedExpiry(t, nil)
		if age := p.MetricClock[0].MetricClockAt.Sub(start); age < bindingEvidenceBound {
			t.Fatalf("the captured clock moved %s past the read's start, short of 90 s", age)
		}
		samples := p.Samples
		if len(samples) != 4 || !samples[0].Sample.Present || samples[2].Sample.Present || samples[3].Sample.Present {
			t.Fatalf("the captured samples are %+v: want the live session and role served, then neither", samples)
		}
		c := r.comparison()
		if err := comparisonSchemaError(t, "#/$defs/binding_gauges", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		requireGauges(t, "the captured expiry", c, ClauseIncomplete, ClausePass)
	})

	t.Run("a sample of 0 at the bound is no absence", func(t *testing.T) {
		t.Parallel()
		r, _, _ := capturedExpiry(t, func(b string) string {
			return b + "envoy_live_sessions{plugin=\"\",plugin_version=\"\"} 0\nenvoy_roles_held 0\n"
		})
		requireGauges(t, "samples of 0 after the move", r.comparison(), "", ClauseFail)
	})

	t.Run("a nil-return refresh still contributing at 90 s fails", func(t *testing.T) {
		t.Parallel()
		r, _, _ := capturedExpiry(t, func(b string) string { return b + servingLines(t) })
		requireGauges(t, "the counts served after the move", r.comparison(), "", ClauseFail)
	})

	t.Run("the bound is exactly 90 s from the read's start", func(t *testing.T) {
		t.Parallel()
		r, p, start := capturedExpiry(t, nil)
		p.MetricClock[0].MetricClockAt = start.Add(bindingEvidenceBound)
		requireGauges(t, "the clock at 90 s", r.comparison(), "", ClausePass)

		r, p, start = capturedExpiry(t, nil)
		p.MetricClock[0].MetricClockAt = start.Add(bindingEvidenceBound - time.Millisecond)
		requireGauges(t, "the clock short of 90 s", r.comparison(), "", ClauseIncomplete)

		r, p, start = capturedExpiry(t, func(b string) string { return b + servingLines(t) })
		p.MetricClock[0].MetricClockAt = start.Add(bindingEvidenceBound)
		p.Expected[1].Contributes, p.Expected[1].Sessions, p.Expected[1].Roles = true, new(uint64(1)), new(uint64(0))
		requireGauges(t, "a contribution expected at 90 s", r.comparison(), "", ClauseFail)
	})

	t.Run("freshness runs from the read's start, never its later completion", func(t *testing.T) {
		t.Parallel()
		// The read started at the clock's reading and was seen settled only after a first move of
		// 30 s; a contribution measured from that completion would stand at 100 s.
		r, p, start := capturedExpiry(t, func(b string) string { return b + servingLines(t) })
		first := p.MetricClock[0]
		p.MetricClock = []BindingGaugeClockMove{{HostAt: p.Expected[0].At.Add(-time.Millisecond), MetricClockAt: start.Add(30 * time.Second)}, {HostAt: first.HostAt, MetricClockAt: start.Add(100 * time.Second)}}
		p.Expected[1].Contributes, p.Expected[1].Sessions, p.Expected[1].Roles = true, new(uint64(1)), new(uint64(0))
		p.Expected[1].At = p.Samples[len(p.Samples)-1].At
		requireGauges(t, "a contribution 100 s after the read's start", r.comparison(), "", ClauseFail)
	})

	t.Run("skipped, failed and nil probes refresh nothing", func(t *testing.T) {
		t.Parallel()
		r, p, _ := capturedExpiry(t, nil)
		p.NoRefresh = append(p.NoRefresh, BindingGaugeNoRefresh{Kind: "skipped", At: p.MetricClock[0].HostAt})
		requireGauges(t, "a skipped confirmation beside the nil probe and the failed read", r.comparison(), "", ClausePass)

		r, p, _ = capturedExpiry(t, nil)
		p.NoRefresh = append(p.NoRefresh, BindingGaugeNoRefresh{Kind: "refreshed", At: p.MetricClock[0].HostAt})
		requireGauges(t, "a result of no known kind", r.comparison(), "", ClauseIncomplete)

		r, p, _ = capturedExpiry(t, nil)
		p.PositiveEvidence[0].Generation = ""
		requireGauges(t, "a positive read with no generation", r.comparison(), "", ClauseIncomplete)
	})

	t.Run("an old generation's or an old subject's read refreshes nothing", func(t *testing.T) {
		t.Parallel()
		for name, read := range map[string]func(e BindingGaugeEvidence) BindingGaugeEvidence{
			"an old generation's read": func(e BindingGaugeEvidence) BindingGaugeEvidence { e.Generation += "-old"; return e },
			"an old subject's read":    func(e BindingGaugeEvidence) BindingGaugeEvidence { e.Subject += ".old"; return e },
		} {
			change := func(p *BindingGaugeProcess, start time.Time) {
				bind := p.PositiveEvidence[0]
				bind.Kind = "bind"
				late := read(p.PositiveEvidence[0])
				late.ReadStartedAt = start.Add(50 * time.Second)
				p.PositiveEvidence = append(p.PositiveEvidence, bind, late)
			}
			r, p, start := capturedExpiry(t, nil)
			change(p, start)
			requireGauges(t, name+", no sample at 91 s", r.comparison(), "", ClausePass)

			r, p, start = capturedExpiry(t, func(b string) string { return b + servingLines(t) })
			change(p, start)
			p.Expected[1].Contributes, p.Expected[1].Sessions, p.Expected[1].Roles = true, new(uint64(1)), new(uint64(0))
			p.Expected[1].At = p.Samples[len(p.Samples)-1].At
			requireGauges(t, name+", a contribution expected at 91 s", r.comparison(), "", ClauseFail)
		}
	})

	t.Run("the metric clock changes no delivery state", func(t *testing.T) {
		t.Parallel()
		for name, change := range map[string]func(*BindingGaugeComparison){
			"delivery ownership changed": func(c *BindingGaugeComparison) { c.Processes[0].Unchanged.DeliveryOwned = false },
			"a relaying=false line":      func(c *BindingGaugeComparison) { c.Processes[0].Unchanged.NoRelayingFalse = false },
		} {
			r, _, _ := capturedExpiry(t, nil)
			c := r.comparison()
			change(&c)
			requireGauges(t, name, c, "", ClauseFail)
		}
	})

	t.Run("the metric clock reaches neither the API cut time nor the census baseline time", func(t *testing.T) {
		t.Parallel()
		r, p, _ := capturedExpiry(t, func(b string) string {
			return cutLine.ReplaceAllString(b, fmt.Sprintf("%s %v", bus.JetStreamAPICutTimestampMetric, float64(start91(t).UnixNano())/1e9))
		})
		if p.Unchanged.RealAPICutTime {
			t.Fatal("the case driver's scrape kept an API cut time of the metric clock as real")
		}
		requireGauges(t, "the API cut time on the metric clock", r.comparison(), "", ClauseFail)

		r, p, _ = capturedExpiry(t, func(b string) string {
			return regexp.MustCompile(`(?m)^envoy_stream_census_baseline_timestamp_seconds .*$`).ReplaceAllString(b, "envoy_stream_census_baseline_timestamp_seconds 1.797063522e+09")
		})
		if p.Unchanged.RealCensusBaselineTime {
			t.Fatal("the case driver's scrape kept a moved census baseline time as real")
		}
		requireGauges(t, "the census baseline time moved", r.comparison(), "", ClauseFail)
	})

	t.Run("a second process of the machine is no contributor while the first contributes", func(t *testing.T) {
		t.Parallel()
		// A2 is derived: a second process of the captured machine, scraped between the first
		// process's contribution and its metric clock's move, its served API cut time placed inside
		// its own scrape.
		second := func(serving bool) BindingGaugeComparison {
			r, p, _ := capturedExpiry(t, nil)
			a2 := capturedGaugeInstance + "2"
			r.g.process(a2, capturedGaugeMachine)
			at := p.Expected[0].At.Add(100 * time.Microsecond)
			body, _, _ := capturedGaugeBody(t, "metric-clock/metrics-after-advance")
			if serving {
				body = append(body, contributing...)
			}
			r.expect(a2, false, at)
			r.scrape(gaugeScrapeAt(t, a2, body, at.Add(10*time.Microsecond), at.Add(200*time.Microsecond), true))
			return r.comparison()
		}
		baseline, _, _ := capturedExpiry(t, nil)
		_, freshness := gaugeVerdicts(t, baseline.comparison())
		requireGauges(t, "A2 serving nothing", second(false), ClausePass, freshness.Status)
		requireGauges(t, "A2 serving the machine's counts", second(true), ClauseFail, freshness.Status)
	})

	t.Run("the gauge rows count the fresh contributing processes alone", func(t *testing.T) {
		t.Parallel()
		labels := map[string]string{"plugin": "", "plugin_version": ""}
		processes := []BindingContributor{
			{InstanceID: capturedGaugeInstance, Owned: true, Fresh: true, Count: 1},
			{InstanceID: capturedGaugeInstance + "2", Owned: false, Fresh: false, Count: 1},
		}
		value := BindingGaugeHarnessValue(liveSessionsSeries, labels, processes)
		sample := func(instance string) ServedSample {
			return ServedSample{Program: cmdListener, InstanceID: instance, Series: liveSessionsSeries, Labels: labels, Type: "gauge", Value: 1, Baseline: new(0.0)}
		}
		for name, served := range map[string][]ServedSample{
			"the contributing process alone":           {sample(capturedGaugeInstance)},
			"both processes of the machine, by its id": {sample(capturedGaugeInstance), sample(capturedGaugeInstance + "2")},
		} {
			rows, err := CompareSeries(served, nil, []HarnessValue{value})
			if err != nil {
				t.Fatal(err)
			}
			want := RowPass
			if len(served) > 1 {
				want = RowFail
			}
			if len(rows) != 1 || rows[0].Verdict != want {
				t.Errorf("%s: the rows are %+v, want one %s", name, rows, want)
			}
		}
		if j := JudgeSeries(SeriesEvidence{Class: ClassBindingFreshContribution, Program: new(1.0), Harness: new(1.0)}); j.Verdict != RowIncomplete {
			t.Errorf("a gauge row with no contributing processes reads %s, want incomplete", j.Verdict)
		}
	})
}

// start91 is the metric clock's reading after the captured 91-second move.
func start91(t *testing.T) time.Time {
	t.Helper()
	var move struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+"metric-clock/advance-91s.json"), &move); err != nil {
		t.Fatal(err)
	}
	var clock listenertest.Clock
	if err := json.Unmarshal([]byte(move.Body), &clock); err != nil {
		t.Fatal(err)
	}
	return clock.Now
}
