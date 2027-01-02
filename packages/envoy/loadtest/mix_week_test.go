package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	weekTestSelector     = `envoy_dispatch_http_request_duration_seconds_count{namespace="example-dispatch"}`
	weekTestMinutes      = "count(count_over_time(" + weekTestSelector + "[1m]))"
	weekTestHours        = "sum by (method, route) (increase(" + weekTestSelector + "[1h]))"
	weekTestDays         = "sum by (method, route) (increase(" + weekTestSelector + "[24h]))"
	weekTestConnected    = `max(envoy_active_sessions{job="example-listener"})`
	weekTestConnectedSum = `sum(envoy_active_sessions{job="example-listener"})`
	weekTestConnectedRaw = `envoy_active_sessions{job="example-listener"}`
	weekTestDispatchDown = `(max(kube_deployment_status_replicas_available{deployment="example-dispatch"}) or vector(0)) < bool 1`
	weekTestListenerDown = `(max(up{job="example-listener"}) or vector(0)) < bool 1`

	weekTestEvents    = "GET /api/v1/issues/{key}/events"
	weekTestAllEvents = "GET /api/v2/events"
	weekTestPages     = "GET /api/v2/events/pages"
	weekTestSearch    = "GET /api/v1/search"
	weekTestResults   = "GET /api/v1/search/results"
	weekTestInbox     = "GET /api/v1/inbox"
	weekTestComment   = "POST /api/v1/issues/{key}/comments"
	weekTestAnswer    = "POST /api/v1/asks/{id}/answer"
	weekTestSocket    = "GET /ws/live"
	weekTestPoller    = "example-poller"
	weekTestRecord    = "https://example.com/record/7"
)

var weekTestFrom = time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)

type weekTestDay struct {
	agents                                             float64
	agentsInHour                                       map[int]float64
	noCounter, noConnected, dispatchDown, listenerDown map[int]bool
	hours                                              [24]map[string]float64
	total                                              map[string]float64
	routes                                             []mixRoute
}

func newWeekTestDay(agents float64) *weekTestDay {
	day := &weekTestDay{
		agents:       agents,
		agentsInHour: map[int]float64{},
		noCounter:    map[int]bool{},
		noConnected:  map[int]bool{},
		dispatchDown: map[int]bool{},
		listenerDown: map[int]bool{},
		total:        map[string]float64{weekTestEvents: 1440},
		routes:       []mixRoute{weekTestRoute(weekTestEvents, 10, 10, mixAgent{Product: "pi-envoy", Requests: 1440})},
	}
	for hour := range day.hours {
		day.hours[hour] = map[string]float64{weekTestEvents: 60}
	}
	return day
}

func weekTestRoute(name string, lines int64, totalMs float64, agents ...mixAgent) mixRoute {
	method, route, _ := strings.Cut(name, " ")
	r := mixRoute{Method: method, Route: route, Basis: mixBasisExact, DBMs: &mixDBMs{Lines: lines, TotalMs: totalMs}, UserAgents: agents}
	for _, agent := range agents {
		r.RequestsPerDay += agent.Requests
	}
	return r
}

func weekTestMark(minutes map[int]bool, from, n int) {
	for minute := from; minute < from+n; minute++ {
		minutes[minute] = true
	}
}

type fakeWeek struct {
	days      []*weekTestDay
	listeners int
	answers   map[string]string
}

type fakeWeekSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

func (f *fakeWeek) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := q.Get("query")
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
	step := map[string]int64{weekTestHours: 3600, weekTestDays: 86400}[query]
	if step == 0 {
		step = 60
	}
	if r.URL.Path != productionTestPromBase+"/api/v1/query_range" || r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken || q.Get("step") != fmt.Sprintf("%ds", step) {
		http.Error(w, "unexpected request "+r.URL.String(), http.StatusBadRequest)
		return
	}
	if answer, ok := f.answers[query]; ok {
		_, _ = fmt.Fprint(w, answer)
		return
	}
	series := map[string]*fakeWeekSeries{}
	add := func(name string, metric map[string]string, at int64, value float64) {
		if series[name] == nil {
			series[name] = &fakeWeekSeries{Metric: metric}
		}
		series[name].Values = append(series[name].Values, [2]any{at, strconv.FormatFloat(value, 'g', -1, 64)})
	}
	byRoute := func(requests map[string]float64, at int64) {
		for name, n := range requests {
			method, route, _ := strings.Cut(name, " ")
			add(name, map[string]string{"method": method, "route": route}, at, n)
		}
	}
	one := func(at int64, value float64) { add("", map[string]string{}, at, value) }
	down := map[bool]float64{true: 1}
	for at := start; at <= end; at += step {
		since := at - step - weekTestFrom.Unix()
		day, minute := f.days[since/86400], int(since%86400/60)
		agents, ok := day.agentsInHour[minute/60]
		if !ok {
			agents = day.agents
		}
		switch query {
		case weekTestMinutes:
			if !day.noCounter[minute] {
				one(at, 3)
			}
		case weekTestHours:
			byRoute(day.hours[minute/60], at)
		case weekTestDays:
			byRoute(day.total, at)
		case weekTestConnected:
			if !day.noConnected[minute] {
				one(at, agents)
			}
		case weekTestConnectedSum:
			one(at, agents*float64(f.listeners))
		case weekTestConnectedRaw:
			for i := range f.listeners {
				instance := fmt.Sprintf("listener-%d", i)
				add(instance, map[string]string{"instance": instance}, at, agents)
			}
		case weekTestDispatchDown:
			one(at, down[day.dispatchDown[minute]])
		case weekTestListenerDown:
			one(at, down[day.listenerDown[minute]])
		default:
			http.Error(w, "unexpected query "+query, http.StatusBadRequest)
			return
		}
	}
	result := make([]*fakeWeekSeries, 0, len(series))
	for _, s := range series {
		result = append(result, s)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": result}})
}

func weekTestCapture(from time.Time, routes []mixRoute) mixDocument {
	return mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: from, To: from.Add(mixDay), Complete: true}, Routes: routes}
}

func writeWeekTestJSON(t *testing.T, path string, v any) string {
	t.Helper()
	if err := writeIndentedJSON(path, v); err != nil {
		t.Fatal(err)
	}
	return path
}

type mixWeekRun struct {
	week  mixWeek
	wrote bool
	table string
	err   error
}

func (run mixWeekRun) route(t *testing.T, name string) mixWeekRoute {
	t.Helper()
	method, route, _ := strings.Cut(name, " ")
	i := slices.IndexFunc(run.week.Routes, func(r mixWeekRoute) bool { return r.Method == method && r.Route == route })
	if i < 0 {
		t.Fatalf("the week holds no route %s: %+v", name, run.week.Routes)
	}
	return run.week.Routes[i]
}

func runMixWeekIn(t *testing.T, dir string, fake *fakeWeek, extra ...string) mixWeekRun {
	t.Helper()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	args := []string{
		"-out", dir, "-prometheus-api", srv.URL + productionTestPromBase, "-requests-selector", weekTestSelector,
		"-connected-query", weekTestConnected, "-dispatch-down-query", weekTestDispatchDown, "-listener-down-query", weekTestListenerDown,
		"-few-agents-under", "50", "-once", weekTestPoller,
	}
	captures := t.TempDir()
	for i, day := range fake.days {
		from := weekTestFrom.Add(time.Duration(i) * mixDay)
		args = append(args, "-capture", writeWeekTestJSON(t, filepath.Join(captures, "mix-"+from.Format(time.DateOnly)+".json"), weekTestCapture(from, day.routes)))
	}
	run := mixWeekRun{err: mixWeekCommand(context.Background(), append(args, extra...), cloudsqlTestTokens)}
	name := weekTestFrom.Format(time.DateOnly) + "-" + weekTestFrom.Add(time.Duration(len(fake.days)-1)*mixDay).Format(time.DateOnly)
	table, err := os.ReadFile(filepath.Join(dir, "MIX-WEEK-"+name+".md"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	run.table = string(table)
	path := filepath.Join(dir, "mix-week-"+name+".json")
	if _, err := os.Stat(path); err == nil {
		run.wrote = true
		if run.week, _, err = readMixWeek(path); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func mixWeekAgainst(t *testing.T, fake *fakeWeek, extra ...string) mixWeekRun {
	t.Helper()
	run := runMixWeekIn(t, t.TempDir(), fake, extra...)
	if run.err != nil {
		t.Fatalf("mix-week: %v", run.err)
	}
	return run
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekPicksTheHourWithTheMostDatabaseTimeForEachAgent(t *testing.T) {
	day := newWeekTestDay(100)
	day.routes = append(day.routes,
		weekTestRoute(weekTestSearch, 4, 400, mixAgent{Product: "pi-envoy", Requests: 8}),
		weekTestRoute(weekTestInbox, 4, 400, mixAgent{Product: "Chrome", Requests: 8}),
		weekTestRoute(weekTestSocket, 4, 4e6, mixAgent{Product: "pi-envoy", Requests: 8}),
		weekTestRoute(weekTestResults, 4, 4, mixAgent{Product: "pi-envoy", Requests: 8}),
		weekTestRoute(weekTestComment, 4, 4, mixAgent{Product: "pi-envoy", Requests: 8}),
		weekTestRoute(weekTestAnswer, 4, 4, mixAgent{Product: "Chrome", Requests: 8}),
	)
	day.total[weekTestInbox] = 1000
	day.hours[3]["GET unmatched"], day.hours[3]["POST refused"] = 1e6, 1e6
	day.hours[7][weekTestSocket] = 500
	day.hours[9][weekTestEvents] = 10_000
	day.hours[10][weekTestResults] = 700
	day.hours[11][weekTestComment] = 300
	day.hours[12][weekTestAnswer] = 1000
	day.hours[13]["HEAD /api/v1/issues/{key}/events"] = 900
	day.hours[14][weekTestSearch] = 500
	day.hours[16][weekTestSearch], day.hours[16][weekTestResults], day.hours[16][weekTestComment], day.agentsInHour[16] = 600, 700, 500, 200
	day.hours[18][weekTestInbox] = 5000
	day.hours[20][weekTestSearch] = 500
	run := mixWeekAgainst(t, &fakeWeek{days: []*weekTestDay{day}})

	if want := weekTestFrom.Add(14 * time.Hour); !run.week.PeakHour.Equal(want) {
		t.Errorf("the peak hour is %s, want %s: 500 searches of 100 ms for 100 agents, the first of two such hours", run.week.PeakHour, want)
	}
	if want := weekTestFrom.Add(9 * time.Hour); !run.week.MostRequestsHour.Equal(want) {
		t.Errorf("the hour with the most requests is %s, want %s", run.week.MostRequestsHour, want)
	}
	if want := weekTestFrom.Add(11 * time.Hour); !run.week.MostWritesHour.Equal(want) {
		t.Errorf("the hour in which the agents write most is %s, want %s: 300 comments of 100 agents, not 500 of 200, nor 1000 answers of people", run.week.MostWritesHour, want)
	}
	if want := weekTestFrom.Add(10 * time.Hour); !run.week.MostSearchesHour.Equal(want) {
		t.Errorf("the hour in which the agents search most is %s, want %s: 700 searches of 100 agents, not 1300 of 200", run.week.MostSearchesHour, want)
	}
	for hour, want := range map[int]struct{ requests, dbMs, writes, searches float64 }{
		3: {60, 0.6, 0, 0}, 7: {560, 0.6, 0, 0}, 9: {10_000, 100, 0, 0}, 10: {760, 7.6, 0, 7}, 11: {360, 3.6, 3, 0}, 12: {1060, 0.6, 0, 0}, 13: {960, 9.6, 0, 0},
		14: {560, 500.6, 0, 5}, 16: {1860, 306.3, 2.5, 6.5}, 18: {5060, 0.6, 0, 0}, 20: {560, 500.6, 0, 5},
	} {
		if got := run.week.Hours[hour]; !near(got.Requests, want.requests) || !near(got.DBMsPerAgent, want.dbMs) || !near(got.WritesPerAgent, want.writes) || !near(got.SearchesPerAgent, want.searches) {
			t.Errorf("hour %d has %g requests and %g ms, %g writes and %g searches for each agent, want %+v", hour, got.Requests, got.DBMsPerAgent, got.WritesPerAgent, got.SearchesPerAgent, want)
		}
	}
	if got := run.route(t, weekTestComment); got.MostWritesRequests != 300 || got.PeakRequests != 0 || got.MostSearchesRequests != 0 {
		t.Errorf("the comments are %+v, want 300 in the hour of the most writes alone", got)
	}
	if got := run.route(t, weekTestResults); got.MostSearchesRequests != 700 || got.PeakRequests != 0 || got.MostWritesRequests != 0 {
		t.Errorf("the search's results are %+v, want 700 in the hour of the most searches alone", got)
	}
	for _, row := range []string{
		"| writes | 0 | 3 | 2027-01-04T11:00Z | none in the peak hour |",
		"| searches | 5 | 7 | 2027-01-04T10:00Z | 1.40 |",
		"| " + weekTestEvents + " | 0.6 | 100 | 2027-01-04T09:00Z | 166.67 |",
	} {
		if !strings.Contains(run.table, row) {
			t.Errorf("the table has no row %q:\n%s", row, run.table)
		}
	}
	if rows := run.week.OwnBusiest; len(rows) != 3 || rows[0].Ratio != nil || rows[1].Ratio == nil || !near(*rows[1].Ratio, 1.4) {
		t.Errorf("the rows beside their own busiest hours are %+v, want writes with no ratio, searches at 1.4 and the one route of over 1000 requests a day", rows)
	}
	if got := run.route(t, weekTestSearch); got.PeakRequests != 500 || got.DBMs != 100 || got.DBMsFrom != "route" {
		t.Errorf("search is %+v, want 500 requests in the peak hour at 100 ms of its own", got)
	}
	if got := run.route(t, weekTestSocket); got.DBMs != 0 || got.DBMsFrom != "" {
		t.Errorf("the live socket is %+v, want no database time", got)
	}
	if i := slices.IndexFunc(run.week.Routes, func(r mixWeekRoute) bool { return !strings.HasPrefix(r.Route, "/") }); i >= 0 {
		t.Errorf("the week holds %+v, which is no address of Dispatch", run.week.Routes[i])
	}
	if run.week.PeakOut == nil || len(run.week.PeakOut) != 0 {
		t.Errorf("minutes %+v of the peak hour are out, want an empty list", run.week.PeakOut)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekLeavesTheConnectedAgentsToTheQuery(t *testing.T) {
	fake := &fakeWeek{days: []*weekTestDay{newWeekTestDay(100)}, listeners: 2}
	for query, want := range map[string]float64{weekTestConnected: 100, weekTestConnectedSum: 200} {
		run := mixWeekAgainst(t, fake, "-connected-query", query)
		if got := run.week.Hours[5].Connected; got != want || run.week.Days[0].Connected != want {
			t.Errorf("%s gives %g agents in the hour and %g in the day, want %g", query, got, run.week.Days[0].Connected, want)
		}
	}
	if run := runMixWeekIn(t, t.TempDir(), fake, "-connected-query", weekTestConnectedRaw); run.err == nil || !strings.Contains(run.err.Error(), weekTestConnectedRaw) || run.wrote {
		t.Errorf("a query that answers a series for each listener gave %v, want a refusal that names it", run.err)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekCountsAnHourAndADayByTheirMinutes(t *testing.T) {
	const hour = 5
	each := func(minutes map[int]bool, hours, n int) {
		for h := range hours {
			weekTestMark(minutes, h*60, n)
		}
	}
	for _, tc := range []struct {
		name                string
		change              func(*weekTestDay)
		hour, day           bool
		hourDown            int
		counter, connected  int
		dayDown, dayCounter int
	}{
		{"57 minutes of the counter", func(d *weekTestDay) { weekTestMark(d.noCounter, hour*60, 3) }, true, true, 0, 57, 60, 0, 1437},
		{"56 minutes of the counter", func(d *weekTestDay) { weekTestMark(d.noCounter, hour*60, 4) }, false, true, 0, 56, 60, 0, 1436},
		{"57 minutes of the agents", func(d *weekTestDay) { weekTestMark(d.noConnected, hour*60, 3) }, true, true, 0, 60, 57, 0, 1440},
		{"56 minutes of the agents", func(d *weekTestDay) { weekTestMark(d.noConnected, hour*60, 4) }, false, true, 0, 60, 56, 0, 1440},
		{"3 minutes down in the hour", func(d *weekTestDay) { weekTestMark(d.dispatchDown, hour*60, 3) }, true, true, 3, 60, 60, 3, 1440},
		{"4 minutes down in the hour", func(d *weekTestDay) { weekTestMark(d.listenerDown, hour*60, 4) }, false, true, 4, 60, 60, 4, 1440},
		{"both down in the same 3 minutes", func(d *weekTestDay) {
			weekTestMark(d.dispatchDown, hour*60, 3)
			weekTestMark(d.listenerDown, hour*60, 3)
		}, true, true, 3, 60, 60, 3, 1440},
		{"each down in 2 minutes of its own", func(d *weekTestDay) {
			weekTestMark(d.dispatchDown, hour*60, 2)
			weekTestMark(d.listenerDown, hour*60+2, 2)
		}, false, true, 4, 60, 60, 4, 1440},
		{"10 minutes down in the day", func(d *weekTestDay) { each(d.dispatchDown, 10, 1) }, true, true, 1, 60, 60, 10, 1440},
		{"11 minutes down in the day", func(d *weekTestDay) { each(d.dispatchDown, 11, 1) }, false, false, 1, 60, 60, 11, 1440},
		{"1368 minutes of the counter", func(d *weekTestDay) { each(d.noCounter, 24, 3) }, true, true, 0, 57, 60, 0, 1368},
		{"1367 minutes of the counter", func(d *weekTestDay) { each(d.noCounter, 24, 3); d.noCounter[1439] = true }, false, false, 0, 57, 60, 0, 1367},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := newWeekTestDay(100)
			tc.change(changed)
			run := mixWeekAgainst(t, &fakeWeek{days: []*weekTestDay{newWeekTestDay(100), changed, newWeekTestDay(100), newWeekTestDay(100)}})
			day, got := run.week.Days[1], run.week.Hours[24+hour]
			if got.Counted != tc.hour || (len(got.Why) == 0) != tc.hour || day.Counted != tc.day || (len(day.Why) == 0) != tc.day {
				t.Errorf("the hour counts %t (%q) and the day %t (%q), want %t and %t, and a reason for each that does not", got.Counted, got.Why, day.Counted, day.Why, tc.hour, tc.day)
			}
			if got.CounterMinutes != tc.counter || got.ConnectedMinutes != tc.connected || got.DownMinutes != tc.hourDown {
				t.Errorf("the hour has %d minutes of the counter, %d of the agents and %d down, want %d, %d and %d", got.CounterMinutes, got.ConnectedMinutes, got.DownMinutes, tc.counter, tc.connected, tc.hourDown)
			}
			if day.CounterMinutes != tc.dayCounter || day.DownMinutes != tc.dayDown {
				t.Errorf("the day has %d minutes of the counter and %d down, want %d and %d", day.CounterMinutes, day.DownMinutes, tc.dayCounter, tc.dayDown)
			}
		})
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekNamesTheMinutesOfThePeakHourThatAreOut(t *testing.T) {
	day := newWeekTestDay(100)
	day.hours[5][weekTestEvents] = 600
	day.noCounter[5*60+7] = true
	day.dispatchDown[5*60+20], day.dispatchDown[5*60+21], day.listenerDown[5*60+21] = true, true, true
	day.listenerDown[6*60] = true
	day.routes = append(day.routes, weekTestRoute(weekTestComment, 4, 4, mixAgent{Product: "pi-envoy", Requests: 8}))
	day.hours[6][weekTestComment] = 100
	run := mixWeekAgainst(t, &fakeWeek{days: []*weekTestDay{day}})
	want := []mixWeekMinute{
		{7, "the counter has no value"},
		{20, "Dispatch had no available pod"},
		{21, "Dispatch had no available pod; no listener answered"},
	}
	if !slices.Equal(run.week.PeakOut, want) {
		t.Errorf("minutes %+v of the peak hour are out, want %+v", run.week.PeakOut, want)
	}
	if want := []mixWeekMinute{{0, "no listener answered"}}; !slices.Equal(run.week.MostWritesOut, want) {
		t.Errorf("minutes %+v of the hour of the most writes are out, want %+v", run.week.MostWritesOut, want)
	}
	if !run.week.MostSearchesHour.IsZero() || !strings.Contains(run.table, "- The agents search in no hour that counts") {
		t.Errorf("a day without a search names the hour %s, or does not say that it has none:\n%s", run.week.MostSearchesHour, run.table)
	}
	day.hours[5][weekTestComment] = 200
	if run = mixWeekAgainst(t, &fakeWeek{days: []*weekTestDay{day}}); !run.week.MostWritesHour.Equal(run.week.PeakHour) || !strings.Contains(run.table, "2027-01-04T05:00Z, the peak hour itself, so no second step is needed for it") {
		t.Errorf("the hour of the most writes is %s and the peak hour %s; want one hour, and the table to say that no second step is needed:\n%s", run.week.MostWritesHour, run.week.PeakHour, run.table)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekTakesTheMeanOfTheDaysRates(t *testing.T) {
	var days []*weekTestDay
	for _, d := range []struct{ agents, requests float64 }{{100, 1000}, {200, 4000}, {400, 400}} {
		day := newWeekTestDay(d.agents)
		day.total = map[string]float64{weekTestEvents: d.requests}
		day.routes = []mixRoute{weekTestRoute(weekTestEvents, 10, 10,
			mixAgent{Product: "pi-envoy", Requests: 40}, mixAgent{Product: "legion-daemon", Requests: 20}, mixAgent{Product: "curl", Requests: 10},
			mixAgent{Product: "Chrome", Requests: 20}, mixAgent{Product: weekTestPoller, Requests: 10})}
		days = append(days, day)
	}
	route := mixWeekAgainst(t, &fakeWeek{days: days}).route(t, weekTestEvents)
	got := route.MeanDay
	want := mixWeekMean{Requests: 1800, AgentsPerConnected: 0.7 * (10 + 20 + 1) / 3, Browsers: 360, Once: 180}
	if !near(got.Requests, want.Requests) || !near(got.AgentsPerConnected, want.AgentsPerConnected) || !near(got.Browsers, want.Browsers) || !near(got.Once, want.Once) {
		t.Errorf("the mean day is %+v, want %+v: the mean of three rates, and not 0.7 x 5400 requests / 700 agents", got, want)
	}
	if len(route.Days) != 3 {
		t.Fatalf("the route has the days %+v, want its three counted ones", route.Days)
	}
	second := route.Days[1]
	if !second.Day.Equal(route.Days[0].Day.Add(24*time.Hour)) || !near(second.Requests, 4000) || !near(second.AgentsPerConnected, 14) || !near(second.Browsers, 800) || !near(second.Once, 400) {
		t.Errorf("the second day is %+v, want its own 4000 requests: 2800 of 200 agents, 800 of browsers and 400 of the poller", second)
	}
}

// TestMixWeekTakesTheLargerOfTheCounterAndTheWholeLog: on a day that counts, a route that the
// capture reads whole has its lines where the counter shows fewer or none, and the file names both
// numbers. A sampled route, a socket route, a day that is left out and every hour keep the counter.
// The searches' share of 5xx answers is that of the counted days' captures.
//
//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekTakesTheLargerOfTheCounterAndTheWholeLog(t *testing.T) {
	agent := func(n float64) mixAgent { return mixAgent{Product: "pi-envoy", Requests: n} }
	sampled := func(r mixRoute, fiveXX float64) mixRoute {
		r.Basis, r.Statuses = mixBasisSample, map[string]float64{"2xx": r.RequestsPerDay - fiveXX, "5xx": fiveXX}
		return r
	}
	var days []*weekTestDay
	for i, inbox := range []float64{12, 40, 30, 12} {
		day := newWeekTestDay(100)
		day.total[weekTestInbox], day.total[weekTestSocket], day.total[weekTestSearch], day.total[weekTestResults] = inbox, 2, 4000, 1000.4
		results := weekTestRoute(weekTestResults, 1, 10, agent(1000))
		results.Statuses = map[string]float64{"2xx": 995, "5xx": 5}
		day.routes = append(day.routes, weekTestRoute(weekTestInbox, 1, 10, agent(30)), weekTestRoute(weekTestPages, 1, 10, agent(9)),
			weekTestRoute(weekTestSocket, 1, 10, agent(8)), sampled(weekTestRoute(weekTestSearch, 1, 10, agent(6000)), []float64{15, 30, 0, 600}[i]), results)
		days = append(days, day)
	}
	run := mixWeekAgainst(t, &fakeWeek{days: days}, "-leave-out", "2027-01-07 "+weekTestRecord+" the daily limit stopped agents")
	for name, want := range map[string]float64{weekTestInbox: (30.0 + 40 + 30) / 3, weekTestPages: 9, weekTestSocket: 2, weekTestSearch: 4000, weekTestResults: 1000.4} {
		if got := run.route(t, name).MeanDay; !near(got.Requests, want) || !near(got.AgentsPerConnected, want/100) {
			t.Errorf("%s has the mean day %+v, want %g requests, all of 100 agents", name, got, want)
		}
	}
	var used []string
	for _, u := range run.week.LogUsed {
		used = append(used, fmt.Sprintf("%s %s %s %g %g", u.Day.Format(time.DateOnly), u.Method, u.Route, u.Counter, u.Log))
	}
	if want := []string{"2027-01-04 " + weekTestInbox + " 12 30", "2027-01-04 " + weekTestPages + " 0 9", "2027-01-05 " + weekTestPages + " 0 9", "2027-01-06 " + weekTestPages + " 0 9"}; !slices.Equal(used, want) {
		t.Errorf("the log's number is used for %q, want %q", used, want)
	}
	if row := "| 2027-01-04 | " + weekTestInbox + " | 12.0 | 30 |"; !strings.Contains(run.table, row) {
		t.Errorf("the table has no row %q:\n%s", row, run.table)
	}
	if got := run.week.Hours[5]; got.Requests != 60 {
		t.Errorf("an hour has %g requests, want the counter's 60", got.Requests)
	}
	if got := run.week.SearchErrors; !near(got.Requests, 7000) || !near(got.FiveXX, 20) || !near(got.Share, 20.0/7000) {
		t.Errorf("the searches' 5xx answers are %+v, want 20 of 7000 on the mean of the three days that count", got)
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekTakesOneDatabaseTimeForEachRoute(t *testing.T) {
	agent := mixAgent{Product: "pi-envoy", Requests: 5000}
	days := []*weekTestDay{newWeekTestDay(100), newWeekTestDay(100), newWeekTestDay(100), newWeekTestDay(100)}
	days[0].routes = []mixRoute{weekTestRoute(weekTestEvents, 2, 20, agent), weekTestRoute(weekTestAllEvents, 30, 360, agent)}
	days[1].routes = []mixRoute{weekTestRoute(weekTestEvents, 8, 20, agent)}
	days[2].routes = []mixRoute{weekTestRoute(weekTestSearch, 4, 400, agent)}
	days[3].routes = []mixRoute{weekTestRoute(weekTestEvents, 1000, 1e6, agent)}
	days[2].total = map[string]float64{weekTestEvents: 1440, weekTestAllEvents: 5, weekTestPages: 5, "HEAD /api/v2/events": 5}
	run := mixWeekAgainst(t, &fakeWeek{days: days}, "-leave-out", "2027-01-07 "+weekTestRecord+" the daily limit stopped agents")
	for name, want := range map[string]mixWeekRoute{
		weekTestEvents:        {DBMs: 4, DBMsFrom: "route"},
		weekTestAllEvents:     {DBMs: 12, DBMsFrom: "route"},
		weekTestPages:         {DBMs: 10, DBMsFrom: "family"},
		"HEAD /api/v2/events": {DBMs: 10, DBMsFrom: "family"},
	} {
		if got := run.route(t, name); !near(got.DBMs, want.DBMs) || got.DBMsFrom != want.DBMsFrom {
			t.Errorf("%s takes %g ms from its %s, want %g from its %s", name, got.DBMs, got.DBMsFrom, want.DBMs, want.DBMsFrom)
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekWritesTheTableAloneWhenItCannotJudgeTheWeek(t *testing.T) {
	week := func(change func(days []*weekTestDay)) *fakeWeek {
		days := []*weekTestDay{newWeekTestDay(100), newWeekTestDay(100), newWeekTestDay(100)}
		change(days)
		return &fakeWeek{days: days}
	}
	hourRow := regexp.MustCompile(`(?m)^\| 2027-01-0\dT`)
	for _, tc := range []struct {
		name string
		fake *fakeWeek
		want string
	}{
		{"two counted days", week(func(days []*weekTestDay) { weekTestMark(days[1].dispatchDown, 0, 11) }), "2 of 3 days"},
		{"no counted day", week(func(days []*weekTestDay) {
			for _, day := range days {
				weekTestMark(day.dispatchDown, 0, 11)
			}
		}), "0 of 3 days"},
		{"a route with no database time", week(func(days []*weekTestDay) { days[1].hours[4][weekTestSearch] = 1 }), weekTestSearch},
		{"an hour that the increase leaves out", week(func(days []*weekTestDay) { days[1].hours[4] = nil }), "2027-01-05T04:00Z"},
		{"a day that the increase leaves out", week(func(days []*weekTestDay) { days[1].total = nil }), "2027-01-05"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if run := runMixWeekIn(t, dir, week(func([]*weekTestDay) {})); run.err != nil || !run.wrote {
				t.Fatalf("a whole week wrote its file %t: %v", run.wrote, run.err)
			}
			run := runMixWeekIn(t, dir, tc.fake)
			if run.err == nil || !strings.Contains(run.err.Error(), tc.want) {
				t.Errorf("mix-week answered %v, want an error that names %s", run.err, tc.want)
			}
			if run.wrote {
				t.Error("a week file is left, though the week gives no peak hour")
			}
			if rows := len(hourRow.FindAllString(run.table, -1)); rows != 72 {
				t.Errorf("the table has %d rows of hours, want 72:\n%s", rows, run.table)
			}
		})
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekLeavesOutTheDayThatAnOperatorNames(t *testing.T) {
	days := []*weekTestDay{newWeekTestDay(40), newWeekTestDay(100), newWeekTestDay(100), newWeekTestDay(100)}
	days[1].hours[8][weekTestEvents] = 90_000
	days[2].hours[8][weekTestEvents] = 600
	fake := &fakeWeek{days: days}
	run := mixWeekAgainst(t, fake, "-leave-out", "2027-01-05 "+weekTestRecord+" the daily limit stopped half of the agents")
	left := run.week.Days[1]
	if left.Counted || len(left.Why) != 1 || !strings.Contains(left.Why[0], weekTestRecord) || !strings.Contains(left.Why[0], "the daily limit stopped half of the agents") {
		t.Errorf("the day that is left out is %+v, want it not counted, with the reason and the link", left)
	}
	if slices.ContainsFunc(run.week.Hours[24:48], func(h mixWeekHour) bool { return h.Counted || len(h.Why) == 0 }) {
		t.Error("an hour of the day that is left out counts, or gives no reason")
	}
	if want := weekTestFrom.Add(56 * time.Hour); !run.week.PeakHour.Equal(want) {
		t.Errorf("the peak hour is %s, want %s, in a counted day", run.week.PeakHour, want)
	}
	if few := run.week.Days[0]; !few.FewAgents || !few.Counted || run.week.Days[2].FewAgents {
		t.Errorf("a day of 40 agents is %+v and one of 100 is %+v; want both counted and the first alone named", few, run.week.Days[2])
	}
	for name, args := range map[string][]string{
		"a day with no capture": {"-leave-out", "2027-01-20 " + weekTestRecord + " a limit"},
		"no link":               {"-leave-out", "2027-01-05 a limit"},
		"no reason":             {"-leave-out", "2027-01-05 " + weekTestRecord},
		"the same day twice":    {"-leave-out", "2027-01-05 " + weekTestRecord + " a limit", "-leave-out", "2027-01-05 " + weekTestRecord + " a pause"},
	} {
		if run := runMixWeekIn(t, t.TempDir(), fake, args...); run.err == nil || run.wrote || run.table != "" {
			t.Errorf("%s: mix-week answered %v and wrote a file %t, want a refusal alone", name, run.err, run.wrote || run.table != "")
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekRefusesAReadingItCannotTrust(t *testing.T) {
	point := func(at time.Time, value string) string {
		return fmt.Sprintf(`"data":{"resultType":"matrix","result":[{"metric":{},"values":[[%d,%q]]}]}`, at.Unix(), value)
	}
	minute := weekTestFrom.Add(time.Minute)
	type answer struct{ name, body, want string }
	everywhere := []answer{
		{"no series", `{"status":"success","data":{"resultType":"matrix","result":[]}}`, "found nothing"},
		{"a series with no point", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[]}]}}`, "found nothing"},
		{"a partial answer", `{"status":"success","isPartial":true,` + point(minute, "1") + `}`, "partial"},
		{"a warning", `{"status":"success","warnings":["example store timed out"],` + point(minute, "1") + `}`, "example store timed out"},
		{"a point outside the day", `{"status":"success",` + point(weekTestFrom, "1") + `}`, "sample 0"},
	}
	down := []answer{
		{"the number of pods", `{"status":"success",` + point(minute, "3") + `}`, "answered 3"},
		{"one minute of the day", `{"status":"success",` + point(minute, "0") + `}`, "1 of 1440 minutes"},
	}
	for query, answers := range map[string][]answer{
		weekTestMinutes:      everywhere,
		weekTestHours:        everywhere,
		weekTestDays:         everywhere,
		weekTestConnected:    everywhere,
		weekTestDispatchDown: slices.Concat(everywhere, down),
		weekTestListenerDown: slices.Concat(everywhere, down),
	} {
		for _, a := range answers {
			t.Run(a.name+" of "+query, func(t *testing.T) {
				run := runMixWeekIn(t, t.TempDir(), &fakeWeek{days: []*weekTestDay{newWeekTestDay(100)}, answers: map[string]string{query: a.body}})
				if run.err == nil || !strings.Contains(run.err.Error(), query) || !strings.Contains(run.err.Error(), a.want) {
					t.Errorf("mix-week answered %v, want a refusal that names %s and says %q", run.err, query, a.want)
				}
				if run.wrote || run.table != "" {
					t.Error("mix-week wrote a file from a reading that it refused")
				}
			})
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (mixWeekCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixWeekRefusesCapturesThatAreNoWholeWeek(t *testing.T) {
	routes := newWeekTestDay(100).routes
	untimed := slices.Clone(routes)
	untimed[0].DBMs = nil
	at := func(day int) time.Time { return weekTestFrom.Add(time.Duration(day) * mixDay) }
	for _, tc := range []struct {
		name string
		docs []mixDocument
		want string
	}{
		{"a day between them is missing", []mixDocument{weekTestCapture(at(0), routes), weekTestCapture(at(2), routes)}, "2027-01-05"},
		{"one day twice", []mixDocument{weekTestCapture(at(0), routes), weekTestCapture(at(0), routes)}, "2027-01-04"},
		{"a day that starts at 04:00", []mixDocument{weekTestCapture(at(0).Add(4*time.Hour), routes)}, "2027-01-04T04:00:00Z"},
		{"no database time", []mixDocument{weekTestCapture(at(0), untimed)}, "db_ms"},
		{"a derived mix", []mixDocument{agentsMix(10)}, "schema 2, a load by agents"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := []string{}
			for i, doc := range tc.docs {
				args = append(args, "-capture", writeWeekTestJSON(t, filepath.Join(dir, fmt.Sprintf("%d.json", i)), doc))
			}
			if run := runMixWeekIn(t, dir, &fakeWeek{}, args...); run.err == nil || !strings.Contains(run.err.Error(), tc.want) {
				t.Errorf("mix-week answered %v, want a refusal that names %s", run.err, tc.want)
			}
		})
	}
}

func TestReadMixWeekRefusesAFileWithNoPeakHour(t *testing.T) {
	t.Parallel()
	peak := weekTestFrom.Add(14 * time.Hour)
	whole := func() mixWeek {
		return mixWeek{Schema: mixWeekSchema, PeakHour: peak, Hours: []mixWeekHour{{Hour: peak.Add(-time.Hour)}, {Hour: peak, Counted: true}, {Hour: peak.Add(time.Hour), Counted: true}}}
	}
	read := func(week mixWeek) (mixWeek, string, error) {
		return readMixWeek(writeWeekTestJSON(t, filepath.Join(t.TempDir(), "week.json"), week))
	}
	if week, sum, err := read(whole()); err != nil || !week.PeakHour.Equal(peak) || len(sum) != 64 {
		t.Fatalf("a whole week file gives the peak hour %s, the SHA-256 %q and %v", week.PeakHour, sum, err)
	}
	steps := func(w *mixWeek) {
		w.MostWritesHour, w.MostSearchesHour, w.MostSearchesOut = peak.Add(time.Hour), peak, []mixWeekMinute{{Minute: 3}}
	}
	named := whole()
	steps(&named)
	if week, _, err := read(named); err != nil || !week.MostWritesHour.Equal(peak.Add(time.Hour)) || !week.MostSearchesHour.Equal(peak) {
		t.Fatalf("a week file with the two other hours gives %s and %s (%v)", week.MostWritesHour, week.MostSearchesHour, err)
	}
	for name, change := range map[string]func(*mixWeek){
		"another schema":               func(w *mixWeek) { w.Schema++ },
		"no counted hour":              func(w *mixWeek) { w.Hours = w.Hours[:1] },
		"a peak hour not in its hours": func(w *mixWeek) { w.PeakHour = peak.Add(5 * time.Hour) },
		"a peak hour that is left out": func(w *mixWeek) { w.PeakHour = peak.Add(-time.Hour) },
		"minute 60 of the peak hour":   func(w *mixWeek) { w.PeakOut = []mixWeekMinute{{Minute: 60}} },
		"a minute before the first":    func(w *mixWeek) { w.PeakOut = []mixWeekMinute{{Minute: -1}} },
		"one minute twice":             func(w *mixWeek) { w.PeakOut = []mixWeekMinute{{Minute: 7}, {Minute: 7}} },
		"minutes out of order":         func(w *mixWeek) { w.PeakOut = []mixWeekMinute{{Minute: 7}, {Minute: 3}} },

		"most writes in an hour that is left out":    func(w *mixWeek) { steps(w); w.MostWritesHour = peak.Add(-time.Hour) },
		"most searches in an hour not in its hours":  func(w *mixWeek) { steps(w); w.MostSearchesHour = peak.Add(5 * time.Hour) },
		"minute 60 of the hour of the most searches": func(w *mixWeek) { steps(w); w.MostSearchesOut = []mixWeekMinute{{Minute: 60}} },
	} {
		week := whole()
		change(&week)
		if _, _, err := read(week); err == nil {
			t.Errorf("%s: readMixWeek took the file", name)
		}
	}
}
