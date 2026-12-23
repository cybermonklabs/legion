package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func pacedGenerator(rngSeed uint64, rate float64, stream uint64, sched schedule, start, winStart, winEnd time.Time, send func(at time.Time) time.Time) *pacer {
	p := newPacer(start, winStart, winEnd)
	openLoopPlan(rngSeed, stream, ratePlan(rate, start, winStart, sched), winStart, winEnd, func(_ *rand.Rand, at time.Time, _ bool) bool {
		p.record(at, send(at))
		return true
	})
	return p
}

func pacingWindow() (start, winStart, winEnd time.Time) {
	start = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	return start, start.Add(10 * time.Second), start.Add(70 * time.Second)
}

func rateDrop(t *testing.T) (sched schedule, start, winStart, winEnd, drop time.Time) {
	t.Helper()
	sched, err := parseSchedule("1x:60s,10x:60s,1x:60s")
	if err != nil {
		t.Fatal(err)
	}
	start = time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	winStart = start.Add(10 * time.Second)
	return sched, start, winStart, winStart.Add(sched.total()), winStart.Add(120 * time.Second)
}

var bothKinds = paceTargets{requests: true, events: true}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func msIs(got *float64, want float64) bool {
	if want < 0 {
		return got == nil
	}
	return got != nil && *got == want
}

func TestPacingSetsAsideAGeneratorThatSleepsThenCatchesUp(t *testing.T) {
	start, winStart, winEnd := pacingWindow()
	stallFrom, stallTo := winStart.Add(20*time.Second), winStart.Add(35*time.Second)
	send := func(at time.Time) time.Time {
		if !at.Before(stallFrom) && at.Before(stallTo) {
			return stallTo.Add(200 * time.Millisecond)
		}
		return at.Add(2 * time.Millisecond)
	}
	latest := map[uint64]time.Duration{}
	tracked := func(stream uint64) func(time.Time) time.Time {
		return func(at time.Time) time.Time {
			sent := send(at)
			if !at.Before(winStart) {
				latest[stream] = max(latest[stream], sent.Sub(at))
			}
			return sent
		}
	}
	reqs := pacedGenerator(1, 60, requestStream, nil, start, winStart, winEnd, tracked(requestStream))
	events := pacedGenerator(1, 4, eventStream, nil, start, winStart, winEnd, tracked(eventStream))
	f := arrivalsOf([]*pacer{reqs}, []*pacer{events})
	if len(f.Warmup) != 10 || len(f.Window) != 60 {
		t.Fatalf("arrivals.json has %d warm-up and %d window seconds, want 10 and 60", len(f.Warmup), len(f.Window))
	}
	// Second 20 may hold an arrival of second 19 sent a moment late; from 21 on nothing is sent.
	for s := 21; s < 35; s++ {
		if got := f.Window[s]; got.RequestsSent != 0 || got.EventsSent != 0 || got.RequestsScheduled == 0 {
			t.Fatalf("stalled second %d: %+v, want arrivals scheduled and none sent", s, got)
		}
	}
	pacing, aside := judgePacing(f, bothKinds)
	if !allSent(pacing.Requests) || !allSent(pacing.Events) {
		t.Errorf("the window sent %+v requests and %+v events; the stall delays arrivals, it loses none", pacing.Requests, pacing.Events)
	}
	if aside == nil {
		t.Fatalf("a generator that caught up fifteen seconds at once is not set aside: %+v", pacing)
	}
	want := map[string]bool{"35 requests": false, "35 events": false}
	for _, s := range aside.Seconds {
		key := fmt.Sprintf("%d %s", s.Second, s.Kind)
		if _, ok := want[key]; !ok {
			t.Errorf("second %d (%s) broke the rule: %+v; only second 35 caught up", s.Second, s.Kind, s)
		}
		want[key] = true
	}
	for key, seen := range want {
		if !seen {
			t.Errorf("set_aside does not name second %s: %+v", key, aside.Seconds)
		}
	}
	if *pacing.Requests.MaxOverSecond != 35 || *pacing.Requests.MaxOver < 10 {
		t.Errorf("the requests' furthest second is %d at %.2fx, want 35 at 10x or more", *pacing.Requests.MaxOverSecond, *pacing.Requests.MaxOver)
	}
	for _, w := range []string{"more than 10% over its schedule in 2 seconds of the window", "the worst, second 35:"} {
		if !strings.Contains(aside.Why, w) {
			t.Errorf("set_aside.why %q lacks %q", aside.Why, w)
		}
	}
	for _, c := range []struct {
		kind   string
		k      pacingKind
		latest time.Duration
	}{{paceRequests, pacing.Requests, latest[requestStream]}, {paceEvents, pacing.Events, latest[eventStream]}} {
		if c.k.MaxLatenessMs == nil || *c.k.MaxLatenessMs != ms(c.latest) || *c.k.MaxLatenessMs < 14_000 {
			t.Errorf("the %s' largest lateness is %v ms, want the stall's %v ms, seconds", c.kind, c.k.MaxLatenessMs, ms(c.latest))
		}
		if c.k.WarmupMaxLatenessMs == nil || *c.k.WarmupMaxLatenessMs != 2 {
			t.Errorf("the %s' largest lateness in the warm-up is %v ms, want 2", c.kind, c.k.WarmupMaxLatenessMs)
		}
	}
}

func TestPacingKeepsAGeneratorOnSchedule(t *testing.T) {
	start, winStart, winEnd := pacingWindow()
	late := func(at time.Time) time.Time { return at.Add(3 * time.Millisecond) }
	for _, rates := range [][2]float64{{60, 4}, {600, 40}} {
		f := arrivalsOf([]*pacer{pacedGenerator(1, rates[0], requestStream, nil, start, winStart, winEnd, late)},
			[]*pacer{pacedGenerator(1, rates[1], eventStream, nil, start, winStart, winEnd, late)})
		pacing, aside := judgePacing(f, bothKinds)
		if aside != nil {
			t.Errorf("%g req/s and %g events/s on schedule is set aside: %s", rates[0], rates[1], aside.Why)
		}
		if *pacing.Requests.MaxOver > 1+overScheduleLimit || *pacing.Events.MaxOver > 1+overScheduleLimit {
			t.Errorf("%g req/s on schedule: furthest seconds %.2fx and %.2fx, want within the tenth", rates[0], *pacing.Requests.MaxOver, *pacing.Events.MaxOver)
		}
		if !allSent(pacing.Requests) || pacing.Requests.SentAfterWindow > 2 {
			t.Errorf("%g req/s: %+v; want every arrival sent in the window, but the few late across its edges", rates[0], pacing.Requests)
		}
	}
}

// allSent says the window sent what it scheduled, give or take two arrivals sent across its
// edges: one of the warm-up's sent in its first second, one of its own after its end.
func allSent(k pacingKind) bool {
	d := k.Sent + k.SentAfterWindow - k.Scheduled
	return d >= -2 && d <= 2
}

// TestPacingJudgesARateDropOnTime: a generator on time that sends every arrival 12 ms after its
// time carries the 10x second's last arrivals into the 1x second after the drop. Counted in the
// second each was sent, that carry-over set most seeds aside (the reviewer measured 241 of 400 at
// 12 ms). Counted in its scheduled second, as an arrival at most lateTolerance late is, every
// second of the window sends exactly what it scheduled, the drop second included, so no seed is
// set aside: at 600 requests a second dropping to 60, and at 400 event writes a second dropping to
// 40.
func TestPacingJudgesARateDropOnTime(t *testing.T) {
	sched, start, winStart, winEnd, _ := rateDrop(t)
	late := func(at time.Time) time.Time { return at.Add(12 * time.Millisecond) }
	for seed := uint64(1); seed <= 20; seed++ {
		f := arrivalsOf([]*pacer{pacedGenerator(seed, 60, requestStream, sched, start, winStart, winEnd, late)},
			[]*pacer{pacedGenerator(seed, 40, eventStream, sched, start, winStart, winEnd, late)})
		if _, aside := judgePacing(f, bothKinds); aside != nil {
			t.Errorf("seed %d: 12 ms late across the 10x to 1x drop is set aside: %s", seed, aside.Why)
		}
		for _, s := range f.Window {
			if s.RequestsSent != s.RequestsScheduled || s.EventsSent != s.EventsScheduled {
				t.Errorf("seed %d, second %d: %+v; want each kind sent as scheduled", seed, s.Second, s)
				break
			}
		}
	}
}

func TestPacingCountsAnArrivalPastTheToleranceWhereItWasSent(t *testing.T) {
	sched, start, winStart, winEnd, drop := rateDrop(t)
	for _, lateness := range []time.Duration{lateTolerance, lateTolerance + time.Millisecond} {
		crossed := map[uint64]int{} // per stream, the arrivals sent into the drop second from before it
		generator := func(rate float64, stream uint64) *pacer {
			return pacedGenerator(1, rate, stream, sched, start, winStart, winEnd, func(at time.Time) time.Time {
				if !at.Before(drop.Add(-150*time.Millisecond)) && at.Before(drop) {
					sent := at.Add(lateness)
					if !sent.Before(drop) {
						crossed[stream]++
					}
					return sent
				}
				return at.Add(12 * time.Millisecond)
			})
		}
		f := arrivalsOf([]*pacer{generator(60, requestStream)}, []*pacer{generator(40, eventStream)})
		_, aside := judgePacing(f, bothKinds)
		before, at := f.Window[119], f.Window[120]
		if crossed[requestStream] < 30 || crossed[eventStream] < 20 {
			t.Fatalf("%s late: %d requests and %d event writes crossed into the drop second; the fixture means about 60 and 40", lateness, crossed[requestStream], crossed[eventStream])
		}
		if lateness <= lateTolerance {
			if aside != nil {
				t.Errorf("%s late, not more than the tolerance, is set aside: %s", lateness, aside.Why)
			}
			if at.RequestsSent != at.RequestsScheduled || at.EventsSent != at.EventsScheduled || before.RequestsSent != before.RequestsScheduled {
				t.Errorf("%s late: drop second %+v, the second before %+v; want each sent as scheduled", lateness, at, before)
			}
			continue
		}
		if at.RequestsSent-at.RequestsScheduled != crossed[requestStream] || at.EventsSent-at.EventsScheduled != crossed[eventStream] ||
			before.RequestsScheduled-before.RequestsSent != crossed[requestStream] {
			t.Errorf("%s late: drop second %+v, the second before %+v; want the %d requests and %d event writes that crossed counted in the drop second",
				lateness, at, before, crossed[requestStream], crossed[eventStream])
		}
		if aside == nil {
			t.Fatalf("%s late, past the tolerance, carried %d requests into the drop second and is not set aside", lateness, crossed[requestStream])
		}
		var seconds []string
		for _, s := range aside.Seconds {
			seconds = append(seconds, fmt.Sprintf("%d %s", s.Second, s.Kind))
		}
		if !slices.Equal(seconds, []string{"120 requests", "120 events"}) {
			t.Errorf("%s late: set aside at %q, want the drop second alone, for each kind", lateness, seconds)
		}
	}
}

func TestPacingDoesNotJudgeASecondWithTooSmallASchedule(t *testing.T) {
	for _, c := range []struct {
		scheduled, sent int
		breaks          bool
	}{
		{0, 1, false}, {1, 3, false}, {4, 6, false}, {0, 11, false},
		{2, 12, true}, {0, 30, true},
		{10, 11, false}, {10, 12, true}, {600, 660, false}, {600, 661, true}, {640, 3540, true},
	} {
		if _, breaks := (secondCount{scheduled: c.scheduled, sent: c.sent}).overSchedule(); breaks != c.breaks {
			t.Errorf("a second scheduled %d that sent %d breaks the rule: %t, want %t", c.scheduled, c.sent, breaks, c.breaks)
		}
	}
	f := arrivalsFile{Window: []arrivalSecond{
		{Second: 0, EventsScheduled: 3, EventsSent: 1, RequestsScheduled: 60, RequestsSent: 60},
		{Second: 1, EventsScheduled: 1, EventsSent: 4, RequestsScheduled: 58, RequestsSent: 59},
		{Second: 2, EventsScheduled: 0, EventsSent: 2, RequestsScheduled: 61, RequestsSent: 60},
	}}
	if _, aside := judgePacing(f, bothKinds); aside != nil {
		t.Errorf("seconds too small to judge set the step aside: %s", aside.Why)
	}
}

func TestPacerCountsWhereEachArrivalFalls(t *testing.T) {
	start, winStart, winEnd := pacingWindow()
	p := newPacer(start, winStart, winEnd)
	p.record(start.Add(1500*time.Millisecond), start.Add(1500*time.Millisecond).Add(lateTolerance))
	p.record(start.Add(2950*time.Millisecond), start.Add(2950*time.Millisecond).Add(lateTolerance+time.Millisecond))
	p.record(winStart.Add(-50*time.Millisecond), winStart.Add(30*time.Millisecond))
	p.record(winStart.Add(-100*time.Millisecond), winStart.Add(100*time.Millisecond))
	p.record(winEnd.Add(-20*time.Millisecond), winEnd.Add(50*time.Millisecond))
	p.record(winEnd.Add(-10*time.Millisecond), winEnd.Add(time.Second))
	for _, c := range []struct {
		name      string
		got, want secondCount
	}{
		{"warm-up second 1 (sent exactly lateTolerance late)", p.warmup[1], secondCount{1, 1}},
		{"warm-up second 2 (sent 1 ms past the tolerance)", p.warmup[2], secondCount{1, 0}},
		{"warm-up second 3", p.warmup[3], secondCount{0, 1}},
		{"warm-up second 9", p.warmup[9], secondCount{2, 1}},
		{"window second 0", p.window[0], secondCount{0, 1}},
		{"window second 59", p.window[59], secondCount{2, 1}},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, c.got, c.want)
		}
	}
	if p.afterWindow != 1 {
		t.Errorf("%d arrivals counted after the window, want 1", p.afterWindow)
	}
}

func TestPacingRecordsTheLargestLateness(t *testing.T) {
	start, winStart, winEnd := pacingWindow()
	a, b, events := newPacer(start, winStart, winEnd), newPacer(start, winStart, winEnd), newPacer(start, winStart, winEnd)
	a.record(start.Add(time.Second), start.Add(time.Second+40*time.Millisecond))
	a.record(winStart.Add(5*time.Second), winStart.Add(5*time.Second+3*time.Millisecond))
	b.record(winStart.Add(-time.Second), winStart.Add(-time.Second+5*time.Millisecond))
	b.record(winEnd.Add(-time.Second), winEnd.Add(1500*time.Millisecond))
	events.record(winStart.Add(time.Second), winStart.Add(time.Second+7*time.Millisecond))
	f := arrivalsOf([]*pacer{a, b}, []*pacer{events})
	for _, c := range []struct {
		name string
		got  *float64
		want float64 // -1: null
	}{
		{"requests_max_lateness_ms", f.RequestsMaxLatenessMs, 2500},
		{"requests_warmup_max_lateness_ms", f.RequestsWarmupMaxLatenessMs, 40},
		{"events_max_lateness_ms", f.EventsMaxLatenessMs, 7},
		{"events_warmup_max_lateness_ms", f.EventsWarmupMaxLatenessMs, -1},
	} {
		if !msIs(c.got, c.want) {
			t.Errorf("arrivals.json %s is %v, want %v (-1: null)", c.name, c.got, c.want)
		}
	}
	pacing, _ := judgePacing(f, bothKinds)
	if !msIs(pacing.Requests.MaxLatenessMs, 2500) || !msIs(pacing.Requests.WarmupMaxLatenessMs, 40) || !msIs(pacing.Events.MaxLatenessMs, 7) || !msIs(pacing.Events.WarmupMaxLatenessMs, -1) {
		t.Errorf("pacing holds %+v and %+v; want the arrivals' largest lateness", pacing.Requests, pacing.Events)
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Requests       float64         `json:"requests_max_lateness_ms"`
		RequestsWarmup float64         `json:"requests_warmup_max_lateness_ms"`
		Events         float64         `json:"events_max_lateness_ms"`
		EventsWarmup   json.RawMessage `json:"events_warmup_max_lateness_ms"`
	}
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	if output.Requests != 2500 || output.RequestsWarmup != 40 || output.Events != 7 || string(output.EventsWarmup) != "null" {
		t.Errorf("recorded lateness = %+v, want request 2500, warm-up 40, event 7 and no warm-up event value", output)
	}
	if pacing.LateToleranceMs != 100 {
		t.Errorf("reported tolerance = %v ms, want 100 ms", pacing.LateToleranceMs)
	}
}

func TestPacingRefusesToJudgeAKindItRecordedNothingOf(t *testing.T) {
	requestsOnly := arrivalsFile{Window: []arrivalSecond{{Second: 0, RequestsScheduled: 60, RequestsSent: 60}}}
	if _, aside := judgePacing(requestsOnly, paceTargets{requests: true}); aside != nil {
		t.Errorf("a step at 0 events/s that recorded no event write is set aside: %s", aside.Why)
	}
	_, aside := judgePacing(requestsOnly, bothKinds)
	if aside == nil {
		t.Fatal("a step that was to send event writes and recorded none is read as on time")
	}
	if !slices.Equal(aside.Unrecorded, []string{paceEvents}) || len(aside.Seconds) != 0 || aside.Seconds == nil ||
		!strings.Contains(aside.Why, "nothing scheduled was recorded of the events, though the step's target for them is above 0") ||
		!strings.Contains(aside.Why, "refuses to judge the step") {
		t.Errorf("set_aside %+v; want unrecorded [events], no second, and why naming the refusal", aside)
	}
	if cell := aside.cell(); cell != "yes: no events recorded" {
		t.Errorf("the pacing table's set-aside cell is %q, want yes: no events recorded", cell)
	}
	_, aside = judgePacing(arrivalsFile{}, bothKinds)
	if aside == nil || !slices.Equal(aside.Unrecorded, []string{paceRequests, paceEvents}) || !strings.Contains(aside.Why, "of the requests or the events") {
		t.Errorf("a step that recorded nothing of either kind: set_aside %+v, want both unrecorded", aside)
	}
	warmupOnly := arrivalsFile{Warmup: []arrivalSecond{{Second: 9, EventsScheduled: 1, EventsSent: 1}}, Window: requestsOnly.Window}
	if _, aside := judgePacing(warmupOnly, bothKinds); aside != nil {
		t.Errorf("event writes recorded in the warm-up alone are refused as unrecorded: %s", aside.Why)
	}
	stalled := arrivalsFile{Window: []arrivalSecond{{Second: 35, RequestsScheduled: 60, RequestsSent: 924}}}
	_, aside = judgePacing(stalled, bothKinds)
	if aside == nil || len(aside.Seconds) != 1 || !slices.Equal(aside.Unrecorded, []string{paceEvents}) ||
		!strings.Contains(aside.Why, "the worst, second 35:") || !strings.Contains(aside.Why, "; nothing scheduled was recorded of the events") {
		t.Errorf("a burst and an unrecorded kind: set_aside %+v, want both reasons", aside)
	} else if cell := aside.cell(); cell != "yes: 1 second, no events recorded" {
		t.Errorf("the set-aside cell is %q, want yes: 1 second, no events recorded", cell)
	}
}

type pacingTestTransport func(*http.Request) (*http.Response, error)

func (f pacingTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func pacingFixtureSeed(size int) seedFile {
	seed := seedFile{Projects: []string{"LGA"}}
	for i := 1; i <= size; i++ {
		seed.Issues = append(seed.Issues, seedIssue{
			Key: fmt.Sprintf("LGA-%d", i), Project: "LGA", ArtifactID: fmt.Sprintf("fixture-doc-%d", i),
		})
	}
	return seed
}

func TestPacingCountsWhatTheGeneratorsSent(t *testing.T) {
	synctest.Test(t, checkPacingGeneratorRecords)
}

func checkPacingGeneratorRecords(t *testing.T) {
	var gets, posts atomic.Int64
	client := &api{base: "http://dispatch.example", token: "fixture", client: &http.Client{Transport: pacingTestTransport(func(r *http.Request) (*http.Response, error) {
		status := http.StatusOK
		switch r.Method {
		case http.MethodGet:
			gets.Add(1)
		case http.MethodPost:
			posts.Add(1)
			status = http.StatusCreated
			if !strings.HasSuffix(r.URL.Path, "/comments") {
				t.Errorf("unexpected write path %s", r.URL.Path)
			}
		default:
			t.Errorf("unexpected generator method %s", r.Method)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}}
	mix, err := parseEventMix("comment=1")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := parseSchedule("1x:1s,2x:1s,1x:1s")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{sessions: 8, events: 20, requests: 40, warmup: time.Second, duration: 3 * time.Second,
		human: 0.1, mix: mix, routes: routes, rngSeed: 1, schedule: plan}
	lg := log.New(io.Discard, "", 0)
	st := newStep(cfg, pacingFixtureSeed(8), lg, 1)
	p := st.pops[0]
	p.wr = newWriter(client, p.sf, p.loop, 1, lg)
	st.openWindow(time.Now())
	ctx := t.Context()
	eventsDone := st.runEvents(ctx, p)
	var requestsDone <-chan struct{}
	p.reqs, requestsDone = st.runRequests(ctx, client, p)
	<-eventsDone
	<-requestsDone

	f := st.arrivals()
	type tally struct{ warmupScheduled, windowScheduled, sent int }
	count := func(kind string, afterWindow int) tally {
		tl := tally{sent: afterWindow}
		for _, s := range f.Warmup {
			tl.warmupScheduled += s.of(kind).scheduled
			tl.sent += s.of(kind).sent
		}
		for _, s := range f.Window {
			tl.windowScheduled += s.of(kind).scheduled
			tl.sent += s.of(kind).sent
		}
		return tl
	}
	reqs, evs := count(paceRequests, f.RequestsSentAfterWindow), count(paceEvents, f.EventsSentAfterWindow)

	if n := int(gets.Load()); n == 0 || reqs.sent != n || reqs.warmupScheduled+reqs.windowScheduled != n {
		t.Errorf("the request generator sent %d requests; its pacer recorded %+v, want all %d scheduled and sent", n, reqs, n)
	}
	if in := len(p.reqs.recs.snapshot()); reqs.windowScheduled != in || p.reqs.dropped.Load() != 0 {
		t.Errorf("the window holds %d request records; its pacer scheduled %d there", in, reqs.windowScheduled)
	}
	writes := p.writes.snapshot()
	if n := int(posts.Load()); n == 0 || len(writes) != n || evs.sent != n || evs.warmupScheduled+evs.windowScheduled != n {
		t.Errorf("the event generator sent %d writes (%d records); its pacer recorded %+v, want all scheduled and sent", n, len(writes), evs)
	}
	warmup, window := make([]int, len(f.Warmup)), make([]int, len(f.Window))
	for _, w := range writes {
		at := time.Unix(0, w.Scheduled)
		if w.InWindow {
			window[int(at.Sub(st.winStart)/time.Second)]++
		} else {
			warmup[int(at.Sub(st.start)/time.Second)]++
		}
	}
	for i, n := range warmup {
		if f.Warmup[i].EventsScheduled != n {
			t.Errorf("warm-up second %d: the pacer scheduled %d event writes, the generator %d", i, f.Warmup[i].EventsScheduled, n)
		}
	}
	for i, n := range window {
		if f.Window[i].EventsScheduled != n {
			t.Errorf("window second %d: the pacer scheduled %d event writes, the generator %d", i, f.Window[i].EventsScheduled, n)
		}
	}
	if _, aside := judgePacing(f, st.paceTargets()); aside != nil && len(aside.Unrecorded) > 0 {
		t.Errorf("a step whose generators fed their pacers is refused as unrecorded: %s", aside.Why)
	}
}

func TestPaceTargetsAreTheKindsTheStepSends(t *testing.T) {
	for _, c := range []struct {
		events, requests float64
		want             paceTargets
	}{{4, 60, bothKinds}, {0, 60, paceTargets{requests: true}}, {4, 0, paceTargets{events: true}}, {0, 0, paceTargets{}}} {
		cfg := runConfig{sessions: 4, events: c.events, requests: c.requests}
		if got := newStep(cfg, pacingFixtureSeed(4), log.New(io.Discard, "", 0), 0).paceTargets(); got != c.want {
			t.Errorf("%g events/s and %g requests/s: targets %+v, want %+v", c.events, c.requests, got, c.want)
		}
	}
}

func TestSetAsideReachesTheTables(t *testing.T) {
	over, second, prompt := 1.02, 17, 3.2
	onTime := &pacingSummary{Requests: pacingKind{Scheduled: 10_800, Sent: 10_800, MaxOver: &over, MaxOverSecond: &second, MaxLatenessMs: &prompt},
		Events: pacingKind{Scheduled: 720, Sent: 720, MaxOver: &over, MaxOverSecond: &second, MaxLatenessMs: &prompt}}
	worst, at, stall := 15.40, 35, 15_180.0
	stalled := &pacingSummary{Requests: pacingKind{Scheduled: 10_800, Sent: 10_800, MaxOver: &worst, MaxOverSecond: &at, MaxLatenessMs: &stall},
		Events: pacingKind{Scheduled: 720, Sent: 720, MaxOver: &over, MaxOverSecond: &second, MaxLatenessMs: &prompt}}
	_, aside := judgePacing(arrivalsFile{Window: []arrivalSecond{{Second: 35, RequestsScheduled: 60, RequestsSent: 924}}}, paceTargets{requests: true})
	unfed, refused := judgePacing(arrivalsFile{Window: []arrivalSecond{{Second: 0, RequestsScheduled: 60, RequestsSent: 60}}}, bothKinds)
	if aside == nil || refused == nil {
		t.Fatalf("the stalled step's set_aside %+v and the step that recorded no event write's %+v: want both set aside", aside, refused)
	}
	steps := []stepData{
		{name: "1x", sum: summary{Config: summaryConfig{Step: "1x"}, Pacing: onTime}},
		{name: "10x", sum: summary{Config: summaryConfig{Step: "10x"}, Pacing: stalled, SetAside: aside}},
		{name: "unfed", sum: summary{Config: summaryConfig{Step: "unfed"}, Pacing: &unfed, SetAside: refused}},
		{name: "old", sum: summary{Config: summaryConfig{Step: "old"}}},
	}
	md := renderTables(steps)
	head, _, _ := strings.Cut(md, "\n## ")
	noted := map[string]string{}
	for line := range strings.SplitSeq(head, "\n") {
		if line, ok := strings.CutPrefix(line, "- **"); ok {
			name, reason, ok := strings.Cut(line, "**: ")
			if ok {
				noted[name] = reason
			}
		}
	}
	if len(noted) != 2 || !strings.Contains(noted["10x"], "second 35") || !strings.Contains(noted["unfed"], "events") {
		t.Errorf("the report lists these steps as set aside: %v, want only the stalled and unfed steps with their reasons", noted)
	}
	const table = "Generator pacing and accept backlog"
	for _, title := range []string{"Events, delivery and requests", table, "Resources"} {
		for _, label := range []string{"10x (set aside)", "unfed (set aside)", "1x", "old"} {
			pacingReportRow(t, md, title, label)
		}
	}
	for label, want := range map[string][]string{
		"10x (set aside)":   {"10,800 / 10,800", "15.40x (s 35)", "15,180", "720 / 720", "1.02x (s 17)", "3", "yes: 1 second"},
		"unfed (set aside)": {"60 / 60", "1.00x (s 0)", "-", "0 / 0", "-", "-", "yes: no events recorded"},
		"1x":                {"10,800 / 10,800", "1.02x (s 17)", "3", "720 / 720", "1.02x (s 17)", "3", "no"},
		"old":               {"-", "-", "-", "-", "-", "-", "-"},
	} {
		row := pacingReportRow(t, md, table, label)
		for i, field := range []string{"requests sent / scheduled", "requests most over schedule", "requests max lateness ms", "events sent / scheduled", "events most over schedule", "events max lateness ms", "set aside"} {
			if got := row[field]; got != want[i] {
				t.Errorf("%s: %q = %q, want %q", label, field, got, want[i])
			}
		}
	}
}

func pacingReportRow(t *testing.T, md, title, label string) map[string]string {
	t.Helper()
	_, text, ok := strings.Cut(md, "\n## "+title+"\n")
	if !ok {
		t.Fatalf("missing %q table", title)
	}
	text, _, _ = strings.Cut(text, "\n## ")
	var columns []string
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if columns == nil {
			columns = cells
			continue
		}
		if len(cells) != len(columns) {
			t.Fatalf("section %q row %q has %d cells for %d columns", title, cells[0], len(cells), len(columns))
		}
		if cells[0] == label {
			row := make(map[string]string, len(cells)-1)
			for i, key := range columns[1:] {
				row[key] = cells[i+1]
			}
			return row
		}
	}
	t.Fatalf("section %q has no %q row", title, label)
	return nil
}
