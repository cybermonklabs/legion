package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	agentsTestPoller   = "example-poller"
	agentsTestTarget   = 22890
	agentsTestMultiple = 190.75
	agentsTestBrowser  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36"
	agentsTestCLI      = "dispatch/21.41.1 (@sjawhar/pi-envoy)"
	agentsTestResults  = "/api/v1/search/results"
	agentsTestPolls    = "/api/v1/agents/{session_id}/answers"
)

var agentsTestHour = time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)

func lineWith(t *testing.T, name string, at time.Time, values map[string]string) loggingEntry {
	t.Helper()
	e := mixFixture(t, name)
	fields, err := parseLineFields(e.TextPayload)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fields {
		if value, ok := values[fields[i].Key]; ok {
			fields[i].Value = value
		}
	}
	e.TextPayload, e.Timestamp = renderLineFields(fields), at
	return e
}

func agentsTestLogging(t *testing.T) *fakeLogging {
	t.Helper()
	logging := &fakeLogging{}
	add := func(n int, name string, after time.Duration, values map[string]string) {
		for i := range n {
			logging.entries = append(logging.entries, lineWith(t, name, agentsTestHour.Add(after+time.Duration(i)*time.Second), values))
		}
	}
	cli := map[string]string{"user_agent": agentsTestCLI, "caller_kind": "token"}
	browser := map[string]string{"user_agent": agentsTestBrowser, "caller_kind": "user"}
	add(4, "issue-read", 5*time.Minute, cli)
	add(2, "issue-read", 6*time.Minute, browser)
	add(2, "issue-read", 7*time.Minute, map[string]string{"user_agent": agentsTestPoller + "/1.0"})
	add(1, "unmatched", 8*time.Minute, nil)
	results := maps.Clone(cli)
	results["route"], results["path"] = agentsTestResults, agentsTestResults
	add(2, "search", 9*time.Minute, results)
	results["status"] = "503"
	add(1, "search", 10*time.Minute, results)
	add(2, "answers-poll", 11*time.Minute, cli)

	const earlier = -5 * time.Hour
	add(3, "key-hole", earlier, cli)
	add(1, "key-hole", earlier+time.Minute, browser)
	add(1, "search", earlier, cli)
	add(1, "question-map", earlier, browser)
	add(2, "write-post", earlier, map[string]string{"user_agent": agentsTestCLI})
	add(1, "priorities-summary", earlier, browser)
	add(3, "priorities-summary", earlier+time.Minute, cli)

	socket := func(name, agent, status string, closes, held time.Duration) {
		add(1, name, closes, map[string]string{"user_agent": agent, "status": status, "elapsed_ms": fmt.Sprint(held.Milliseconds())})
	}
	socket("ws-live", agentsTestBrowser, "101", 30*time.Minute, 30*time.Minute)
	socket("ws-live", "pi-envoy/21.41.1", "101", 70*time.Minute, 2*time.Hour)
	socket("ws-live", agentsTestBrowser, "101", 90*time.Minute, 10*time.Minute)
	socket("ws-live", "pi-envoy/21.41.1", "499", 65*time.Minute, time.Hour)
	socket("ws-doc", agentsTestBrowser, "101", 7*time.Hour, 8*time.Hour)
	return logging
}

func agentsTestWeek(captureSHA256 string) mixWeek {
	day := agentsTestHour.Truncate(24 * time.Hour)
	return mixWeek{Schema: mixWeekSchema, From: day, To: day.Add(48 * time.Hour), Queries: map[string]string{"connected": mixTestSessionsQuery},
		CaptureSHA256: []string{captureSHA256}, Once: []string{agentsTestPoller},
		Days: []mixWeekDay{{Day: day, Counted: true, Connected: 120}, {Day: day.Add(24 * time.Hour), Why: []string{"down 12 minutes"}, DownMinutes: 12}},
		Hours: []mixWeekHour{{Hour: agentsTestHour.Add(-time.Hour), Counted: true, Connected: 120, DBMsPerAgent: 10},
			{Hour: agentsTestHour, Counted: true, Connected: 120, DBMsPerAgent: 25}},
		PeakHour: agentsTestHour, MostRequestsHour: agentsTestHour.Add(-time.Hour),
		Routes: []mixWeekRoute{
			{Method: "GET", Route: "/api/v1/issues/{key}", PeakRequests: 16, MeanDay: mixWeekMean{Requests: 50, AgentsPerConnected: 0.4}},
			{Method: "GET", Route: "/api/v1/issues/{key}/events", PeakRequests: 40, MeanDay: mixWeekMean{Requests: 900, AgentsPerConnected: 7}},
			{Method: "GET", Route: "/api/v1/issues/{key}/references", PeakRequests: 12, MeanDay: mixWeekMean{Requests: 90, AgentsPerConnected: 0.7}},
			{Method: "GET", Route: "/api/v1/search", MeanDay: mixWeekMean{Requests: 48, AgentsPerConnected: 0.2, Browsers: 24}},
			{Method: "GET", Route: "/api/v1/references/questions", MeanDay: mixWeekMean{Requests: 2400, AgentsPerConnected: 20}},
			{Method: "POST", Route: "/api/v1/issues/{key}/comments", MeanDay: mixWeekMean{Requests: 500, AgentsPerConnected: 4}},
			{Method: "GET", Route: "/api/v1/priorities", MeanDay: mixWeekMean{Requests: 4, AgentsPerConnected: 0.02}},
			{Method: "GET", Route: accesslog.LiveSocketRoute, PeakRequests: 1, MeanDay: mixWeekMean{Requests: 4}},
			{Method: "GET", Route: mixDocSocketRoute, MeanDay: mixWeekMean{Requests: 1}},
			{Method: "GET", Route: agentsTestResults, MeanDay: mixWeekMean{Requests: 3, AgentsPerConnected: 0.025}},
			{Method: "GET", Route: agentsTestPolls, PeakRequests: 2, MeanDay: mixWeekMean{Requests: 48, AgentsPerConnected: 0.4}},
		},
		LogUsed:      []mixWeekLogUsed{{Day: day, Method: "GET", Route: agentsTestResults, Log: 3}},
		SearchErrors: mixErrorShare{Requests: 4, FiveXX: 1, Share: 0.25}}
}

func stepOf(w *mixWeek, by string) {
	w.PeakHour, w.Hours[0].Connected = w.Hours[0].Hour, 60
	for i := range w.Routes {
		r := &w.Routes[i]
		counted := r.PeakRequests
		r.PeakRequests, r.MostWritesRequests, r.MostSearchesRequests = 7777, 8888, 9999
		if by == mixChosenByWrites {
			r.MostWritesRequests = counted
		} else {
			r.MostSearchesRequests = counted
		}
	}
	w.MostWritesHour, w.MostSearchesHour = agentsTestHour, agentsTestHour
	if by == mixChosenByWrites {
		w.MostSearchesHour = w.Hours[0].Hour
	} else {
		w.MostWritesHour = w.Hours[0].Hour
	}
}

type agentsTestInputs struct {
	hourPath, capturePath, captureSHA256 string
}

func writeTestJSON(t *testing.T, name string, v any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := writeIndentedJSON(path, v); err != nil {
		t.Fatal(err)
	}
	return path
}

func readTestJSON[T any](t *testing.T, path string) T {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return v
}

func newAgentsTestInputs(t *testing.T, more ...loggingEntry) agentsTestInputs {
	t.Helper()
	logging := agentsTestLogging(t)
	logging.entries = append(logging.entries, more...)
	run := runMixFetchAgainst(t, logging)
	if run.err != nil {
		t.Fatal(run.err)
	}
	if err := mixFetchOf(t, run.dir, logging, "-whole-hour", agentsTestHour.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	return agentsTestInputs{hourPath: filepath.Join(run.dir, "mix-hour-2026-11-30T22.json"),
		capturePath: filepath.Join(run.dir, "mix-2026-11-30.json"), captureSHA256: sha256Hex([]byte(run.json))}
}

func (in agentsTestInputs) derive(t *testing.T, change func(*mixWeek), extra ...string) (string, error) {
	t.Helper()
	week := agentsTestWeek(in.captureSHA256)
	if change != nil {
		change(&week)
	}
	out := t.TempDir()
	args := append([]string{"-week", writeTestJSON(t, "week.json", week), "-hour-count", in.hourPath, "-schedule", mixScheduleFixture,
		"-target", fmt.Sprint(agentsTestTarget), "-registered", "2289", "-once", agentsTestPoller, "-judged-route", "GET /api/v1/search",
		"-rules-version", "12", "-rates-version", "15", "-out", out}, extra...)
	if !slices.Contains(extra, "-capture") {
		args = append(args, "-capture", in.capturePath)
	}
	if !slices.Contains(extra, "-closes") && !slices.Contains(extra, "-close-share") {
		args = append(args, "-close-share", "0")
	}
	return filepath.Join(out, "mix-agents-2026-11-30T22.json"), runMixAgents(args)
}

// TestARouteWithNoRequestInTheHourIsPlannedAtItsHighestDay: with -highest-day the planned rate is
// the highest counted day's by its requests at this load, where an agent's weigh more than a
// browser's, and the required rate stays the mean day's. A route with requests in the hour, and the
// whole mix without the flag, keep what they had.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestARouteWithNoRequestInTheHourIsPlannedAtItsHighestDay(t *testing.T) {
	in := newAgentsTestInputs(t)
	const searches, questions, events = "GET /api/v1/search", "GET /api/v1/references/questions", "GET /api/v1/issues/{key}/events"
	day := agentsTestHour.Truncate(24 * time.Hour)
	days := func(w *mixWeek) {
		for i := range w.Routes {
			r := &w.Routes[i]
			r.Days = []mixWeekRouteDay{{Day: day, mixWeekMean: r.MeanDay}, {Day: day.Add(24 * time.Hour), mixWeekMean: r.MeanDay}}
			if name := mixEntryName(r.Method, r.Route, ""); name == searches {
				r.Days[0].mixWeekMean = mixWeekMean{Requests: 96, AgentsPerConnected: 0.1, Browsers: 48}
				r.Days[1].mixWeekMean = mixWeekMean{Requests: 36, AgentsPerConnected: 0.3}
			}
		}
	}
	path, err := in.derive(t, days, "-highest-day")
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := readMixFile(path)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := doc.plannedRoutes(nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		name             string
		planned, require float64
		day              time.Time
	}{
		{searches, 1.5 * agentsTestMultiple, agentsTestMultiple + 10, day.Add(24 * time.Hour)},
		{questions, 100 * agentsTestMultiple, 100 * agentsTestMultiple, day},
		{events, 30*agentsTestMultiple + 10*10, 30*agentsTestMultiple + 10*10, time.Time{}},
	} {
		i := slices.IndexFunc(planned, func(p mixPlannedRoute) bool { return p.Method+" "+p.Route == want.name })
		if i < 0 {
			t.Errorf("%s has no planned rate", want.name)
			continue
		}
		p := planned[i]
		if !within(p.PerSecond*3600, want.planned, 1e-6) || !within(p.RequiredPerSecond*3600, want.require, 1e-6) || !p.HighestDay.Equal(want.day) {
			t.Errorf("%s: %g planned and %g required in the hour, highest day %s; want %g, %g and %s", want.name, p.PerSecond*3600, p.RequiredPerSecond*3600, p.HighestDay, want.planned, want.require, want.day)
		}
	}
	if _, err := in.derive(t, nil, "-highest-day"); err == nil || !strings.Contains(err.Error(), "make the week's file again") {
		t.Errorf("a week's file without the days: got %v, want a refusal that asks for a new one", err)
	}
	without, err := in.derive(t, days)
	if err != nil {
		t.Fatal(err)
	}
	if r := agentsMixRoute(t, readTestJSON[mixDocument](t, without), searches); r.MeanInHour != nil || !r.HighestDay.IsZero() || !within(r.InHour.Browsers, 1, 1e-9) {
		t.Errorf("without -highest-day the search has %+v, want its mean day alone", r)
	}
	low := doc
	low.Routes = slices.Clone(doc.Routes)
	i := slices.IndexFunc(low.Routes, func(r mixRoute) bool { return r.Route == "/api/v1/search" })
	low.Routes[i].MeanInHour = &mixClientCounts{Agents: 2}
	if err := low.checkAgents(); err == nil || !strings.Contains(err.Error(), "under the mean day's") {
		t.Errorf("a highest day under the mean day: got %v, want a refusal", err)
	}
}

func agentsMixFile(t *testing.T) string {
	t.Helper()
	path, err := newAgentsTestInputs(t).derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func agentsMixRoute(t *testing.T, doc mixDocument, name string) mixRoute {
	t.Helper()
	i := slices.IndexFunc(doc.Routes, func(r mixRoute) bool { return mixEntryName(r.Method, r.Route, "") == name })
	if i < 0 {
		t.Fatalf("the mix holds no route %s", name)
	}
	return doc.Routes[i]
}

func linesBesideTheSample(t *testing.T, unsampled, undersampled string) []loggingEntry {
	t.Helper()
	var lines []loggingEntry
	add := func(route string, at time.Time) {
		lines = append(lines, lineWith(t, "priorities-summary", at, map[string]string{"user_agent": agentsTestCLI, "caller_kind": "token", "route": route, "path": route}))
	}
	starts := mixSampleStarts(mixTestFrom)
	inHour := 0
	for _, start := range starts {
		if start.Truncate(time.Hour).Equal(agentsTestHour) {
			n := min(5, 18-inHour)
			inHour += n
			for i := range n {
				add(undersampled, start.Add(time.Duration(i+1)*time.Second))
			}
			continue
		}
		// mix-fetch reads the request counter by the clock minute, so a window that starts inside one
		// agrees with its lines only where both minutes it touches have them at an even rate.
		for minute := start.Truncate(time.Minute); minute.Before(start.Add(mixSampleWindow)); minute = minute.Add(time.Minute) {
			for i := range 6 {
				add(undersampled, minute.Add(time.Duration(i)*10*time.Second))
			}
		}
	}
	outside := func(route string, n int, every time.Duration) {
		for at := agentsTestHour; n > 0; at = at.Add(every) {
			if !slices.ContainsFunc(starts, func(start time.Time) bool { return !at.Before(start) && at.Before(start.Add(mixSampleWindow)) }) {
				add(route, at)
				n--
			}
		}
	}
	outside(undersampled, 913-inHour, 3*time.Second)
	outside(unsampled, 73, 40*time.Second)
	return lines
}

// TestTheMixByAgentsScalesEachGroupByItsOwnMultiple: at the multiple of the file, 190.75 for 120
// connected agents, a route's agents come 190.75 times, its browsers ten times and the poller once.
// The counter's number is split by the hour's lines, else by the day's, else it is the agents'. A
// route that is judged alone and had no request takes a 24th of its mean day; any other keeps 0.
// Where the hour has more lines than the counter says, as for the search's results, its lines are
// the number, and the file names both; a socket route keeps the counter's, since its lines are
// written at the closes. No rate comes from the sampled minutes: a route with none of its 73
// requests in them, and one with 270 by them and 913 in the hour, have the hour's number.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheMixByAgentsScalesEachGroupByItsOwnMultiple(t *testing.T) {
	const unsampled, undersampled = "/api/v1/projects", "/api/v1/me/asks/waiting-count"
	in := newAgentsTestInputs(t, linesBesideTheSample(t, unsampled, undersampled)...)
	if r := agentsMixRoute(t, readTestJSON[mixDocument](t, in.capturePath), "GET "+undersampled); r.RequestsPerHour[22] != 270 || r.Basis != mixBasisSample {
		t.Fatalf("the capture gives GET %s %g requests in the hour (%s), want 270 from the sample", undersampled, r.RequestsPerHour[22], r.Basis)
	}
	besideTheSample := func(w *mixWeek) {
		w.Routes = append(w.Routes, mixWeekRoute{Method: "GET", Route: unsampled, PeakRequests: 73.4, MeanDay: mixWeekMean{Requests: 73}},
			mixWeekRoute{Method: "GET", Route: undersampled, PeakRequests: 905, MeanDay: mixWeekMean{Requests: 4000}})
	}
	path, err := in.derive(t, besideTheSample)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := readMixFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a, first := doc.Agents, path
	if doc.Schema != mixAgentsSchema || a.Multiple != agentsTestMultiple || a.Connected != 120 || a.Target != agentsTestTarget || a.Registered != 2289 || !a.Hour.Equal(agentsTestHour) || a.DBMsPerAgent != 25 {
		t.Fatalf("schema %d, agents %+v", doc.Schema, a)
	}
	for _, want := range []struct {
		name    string
		inHour  mixClientCounts
		planned float64
		basis   mixBasis
	}{
		{"GET /api/v1/issues/{key}", mixClientCounts{Agents: 8, Browsers: 4, Once: 4}, 8*agentsTestMultiple + 4*10 + 4, mixBasisCounter},
		{"GET /api/v1/issues/{key}/events", mixClientCounts{Agents: 30, Browsers: 10}, 30*agentsTestMultiple + 10*10, mixBasisCounter},
		{"GET /api/v1/issues/{key}/references", mixClientCounts{Agents: 12}, 12 * agentsTestMultiple, mixBasisCounter},
		{"GET /api/v1/search", mixClientCounts{Agents: 1, Browsers: 1}, agentsTestMultiple + 10, mixBasisAverage},
		{"GET /api/v1/references/questions", mixClientCounts{Agents: 100}, 100 * agentsTestMultiple, mixBasisAverage},
		{"POST /api/v1/issues/{key}/comments", mixClientCounts{}, 0, mixBasisCounter},
		{"GET " + agentsTestResults, mixClientCounts{Agents: 3}, 3 * agentsTestMultiple, mixBasisCounter},
		{"GET " + unsampled, mixClientCounts{Agents: 73.4}, 73.4 * agentsTestMultiple, mixBasisCounter},
		{"GET " + undersampled, mixClientCounts{Agents: 913}, 913 * agentsTestMultiple, mixBasisCounter},
	} {
		r := agentsMixRoute(t, doc, want.name)
		got := r.RequestsPerHour[22] * a.Multiple
		if !within(r.InHour.Agents, want.inHour.Agents, 1e-9) || !within(r.InHour.Browsers, want.inHour.Browsers, 1e-9) || !within(r.InHour.Once, want.inHour.Once, 1e-9) || !within(got, want.planned, 1e-6) || r.Basis != want.basis {
			t.Errorf("%s: in_hour %+v, %g requests planned, basis %s; want %+v, %g, %s", want.name, *r.InHour, got, r.Basis, want.inHour, want.planned, want.basis)
		}
	}
	if keys := agentsMixRoute(t, doc, "GET /api/v1/issues/{key}/references").Keys; len(keys) != 1 || keys[0].Hole != "key" || keys[0].RestWeight != 1 {
		t.Errorf("a route that no log line shows has the keys %+v, want a draw of any issue", keys)
	}
	if r := agentsMixRoute(t, doc, "POST /api/v1/issues/{key}/comments"); r.RequestsPerDay != 500 {
		t.Errorf("a route without a request in the hour has %g requests a day, want the mean day's 500", r.RequestsPerDay)
	}
	if i := slices.IndexFunc(doc.Routes, func(r mixRoute) bool { return r.Route == mixUnmatchedRoute }); i >= 0 {
		t.Errorf("the mix holds %+v, requests to no address of Dispatch", doc.Routes[i])
	}
	if left := a.NoAddress; len(left) != 1 || left[0].Route != mixUnmatchedRoute || left[0].InHour != (mixClientCounts{Agents: 1}) || !within(left[0].PerSecond, agentsTestMultiple/3600, 1e-9) {
		t.Errorf("the requests to no address of Dispatch are %+v, want the hour's one, left out by name with its rate at this load", left)
	}

	perSecond := map[string]float64{}
	inHour := map[string]float64{}
	for _, g := range a.Groups {
		perSecond[g.Name], inHour[g.Name] = g.PlannedPerSecond, g.RequestsInHour
	}
	if !within(perSecond[mixGroupBrowsers], 150.0/3600, 1e-9) || !within(perSecond[mixGroupOnce], 4.0/3600, 1e-9) || !within(inHour[mixGroupBrowsers], 14, 1e-9) || !within(inHour[mixGroupOnce], 4, 1e-9) {
		t.Errorf("groups %+v, want the browsers at 150 and the poller at 4 requests in the hour, of 14 and 4 in production's", a.Groups)
	}
	wantSockets := []mixAgentSocket{
		{Method: "GET", Route: accesslog.LiveSocketRoute, MustHave: agentsTestMultiple + 5, InHour: mixClientCounts{Agents: 1, Browsers: 0.5}},
		{Method: "GET", Route: mixDocSocketRoute, MustHave: 10, InHour: mixClientCounts{Browsers: 1}},
	}
	for _, want := range wantSockets {
		i := slices.IndexFunc(a.Sockets, func(s mixAgentSocket) bool { return s.Route == want.Route })
		if i < 0 || !within(a.Sockets[i].MustHave, want.MustHave, 1e-6) || !within(a.Sockets[i].InHour.Agents, want.InHour.Agents, 1e-6) || !within(a.Sockets[i].InHour.Browsers, want.InHour.Browsers, 1e-6) {
			t.Errorf("the sockets %+v hold no %+v", a.Sockets, want)
		}
	}
	var differs []string
	for _, d := range a.Differs {
		differs = append(differs, fmt.Sprintf("%s %s %g %g", d.Method, d.Route, d.Counter, d.Log))
	}
	if want := []string{"GET /api/v1/issues/{key} 16 8", "GET /api/v1/issues/{key}/events 40 0", "GET /api/v1/issues/{key}/references 12 0", "GET /api/v1/search/results 0 3"}; !slices.Equal(differs, want) {
		t.Errorf("the counter and the log differ on %q, want %q", differs, want)
	}
	if used := a.LogUsed; !slices.Equal(used.Hour, []mixCountDiffers{{"GET", undersampled, 905, 913}, {"GET", agentsTestResults, 0, 3}}) || !slices.Equal(used.Days, agentsTestWeek("").LogUsed) {
		t.Errorf("the log's number is used for %+v, want 913 for 905 and 3 for 0 in the hour, and the week's days", used)
	}
	if want := (mixSearchErrors{Hour: mixErrorShare{Requests: 3, FiveXX: 1, Share: 1.0 / 3}, MeanDay: agentsTestWeek("").SearchErrors}); a.SearchErrors != want {
		t.Errorf("the searches' 5xx answers are %+v, want %+v: one of the hour's three, and the week's mean day", a.SearchErrors, want)
	}
	const issue, live = "GET /api/v1/issues/{key}", "GET " + accesslog.LiveSocketRoute
	if path, err = in.derive(t, func(w *mixWeek) {
		besideTheSample(w)
		for i := range w.Routes {
			switch w.Routes[i].Route {
			case "/api/v1/issues/{key}":
				w.Routes[i].PeakRequests = 5
			case accesslog.LiveSocketRoute:
				w.Routes[i].PeakRequests = 0.5
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	under := readTestJSON[mixDocument](t, path)
	if got, want := *agentsMixRoute(t, under, issue).InHour, (mixClientCounts{Agents: 4, Browsers: 2, Once: 2}); got != want {
		t.Errorf("with 5 requests by the counter and 8 lines the issue read has in_hour %+v, want the lines' %+v", got, want)
	}
	if got := agentsMixRoute(t, under, live).InHour.sum(); !within(got, 0.5, 1e-9) {
		t.Errorf("with 0.5 requests by the counter and 1 line the live socket's route has %g requests, want the counter's", got)
	}
	if used := under.Agents.LogUsed.Hour; len(used) != 3 || used[0] != (mixCountDiffers{"GET", "/api/v1/issues/{key}", 5, 8}) {
		t.Errorf("the log's number is used for %+v, want the issue read, 5 by the counter and 8 lines, before the two others", used)
	}
	if b, err := os.ReadFile(mixScheduleFixture); err != nil || a.ScheduleSHA256 != sha256Hex(b) {
		t.Errorf("schedule_sha256 %s is not %s's (%v)", a.ScheduleSHA256, mixScheduleFixture, err)
	}
	if a.Page != (mixAgentsPage{Rules: "12", Rates: "15"}) || len(a.Days) != 2 || a.Days[1].Why == nil || len(a.Hours) != 2 {
		t.Errorf("page %+v, days %+v, hours %+v, want the flags' versions and the week's days and hours whole", a.Page, a.Days, a.Hours)
	}
	if a.ChosenBy != mixChosenByDBTime || !a.JudgedHour.IsZero() {
		t.Errorf("the peak hour's mix is chosen by %q and names the judged hour %s, want database time and none", a.ChosenBy, a.JudgedHour)
	}

	for _, by := range []string{mixChosenByWrites, mixChosenBySearches} {
		var week mixWeek
		step, err := in.derive(t, func(w *mixWeek) {
			besideTheSample(w)
			stepOf(w, by)
			week = *w
		}, "-schedule", "")
		if err != nil {
			t.Fatalf("by %s: %v", by, err)
		}
		got := readTestJSON[mixDocument](t, step)
		if s := got.Agents; s.ChosenBy != by || !s.JudgedHour.Equal(week.PeakHour) || s.ScheduleSHA256 != "" || s.Multiple != agentsTestMultiple || s.DBMsPerAgent != 25 {
			t.Errorf("by %s: the mix is %+v, want it to name what chose its hour and the judged hour, no schedule, and the multiple of its own hour's 120 agents", by, s)
		}
		if whole := readTestJSON[mixDocument](t, first); !reflect.DeepEqual(got.Routes, whole.Routes) || !reflect.DeepEqual(got.Agents.Sockets, whole.Agents.Sockets) {
			t.Errorf("by %s: the routes or the sockets differ from those of the same counts as a peak hour", by)
		}
		if words := got.Agents.stepWords(week); !strings.Contains(words, "the judged hour from 2026-11-30T21:00:00Z") || strings.Contains(words, "no second step") {
			t.Errorf("by %s: mix-agents says %q, want the judged hour and nothing of a step that is not needed", by, words)
		}
	}
	for _, twice := range []struct {
		peak, writes, searches time.Time
		by, also               string
	}{
		{agentsTestHour.Add(-time.Hour), agentsTestHour, agentsTestHour, mixChosenByWrites, mixChosenBySearches},
		{agentsTestHour, agentsTestHour, agentsTestHour.Add(-time.Hour), mixChosenByDBTime, mixChosenByWrites},
	} {
		week := mixWeek{PeakHour: twice.peak, MostWritesHour: twice.writes, MostSearchesHour: twice.searches}
		choice, err := week.choiceOf(agentsTestHour)
		if err != nil || choice.by != twice.by {
			t.Errorf("an hour chosen by %s and by %s is taken as chosen by %q (%v)", twice.by, twice.also, choice.by, err)
		}
		words := (&mixAgents{Hour: agentsTestHour, ChosenBy: choice.by}).stepWords(week)
		if want := "it is also the hour chosen by " + twice.also + ", so this one mix answers both and no second step is needed"; !strings.Contains(words, want) {
			t.Errorf("an hour chosen by %s and by %s: mix-agents says %q, want %q", twice.by, twice.also, words, want)
		}
	}
}

// TestTheReplayOfAMixByAgentsPlansTheRequiredRates: at the file's multiple the plan has the target's
// sessions, the fixed number of registered ones, the sockets that each socket route must have, and
// each route at its required rate or a rounding above it. Another multiple, hour or schedule, a
// phase, and a file whose block does not fit its numbers are refused.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheReplayOfAMixByAgentsPlansTheRequiredRates(t *testing.T) {
	in := newAgentsTestInputs(t)
	path, err := in.derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	stepPath, err := in.derive(t, func(w *mixWeek) { stepOf(w, mixChosenByWrites) }, "-schedule", "")
	if err != nil {
		t.Fatal(err)
	}
	multiple := []string{"-rate-multiple", "190.75", "-session-multiple", "190.75"}
	shaped := append([]string{"-schedule", mixScheduleFixture}, multiple...)
	plan := func(mix string, args ...string) (mixPlanCounts, error) {
		return mixReplayPlanOf(append([]string{"-source", "mix", "-mix", mix, "-copy", copyFixtureFile, "-duration", "3m"}, args...))
	}
	p, err := plan(path, shaped...)
	if err != nil {
		t.Fatal(err)
	}
	if p.Sessions != agentsTestTarget || p.Registered != 2289 || p.LiveSockets != 196 || p.DocSockets != 10 {
		t.Errorf("%d sessions, %d registered, %d live and %d document sockets; want 22890, 2289, 196 and 10", p.Sessions, p.Registered, p.LiveSockets, p.DocSockets)
	}
	doc := readTestJSON[mixDocument](t, path)
	routes, err := doc.plannedRoutes(nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) < 7 {
		t.Fatalf("plannedRoutes gives %d routes: %+v", len(routes), routes)
	}
	for _, r := range routes {
		if r.PerSecond < r.RequiredPerSecond*(1-1e-9) || !within(r.PerSecond, r.RequiredPerSecond, 1e-6) || r.Added {
			t.Errorf("%s %s is planned at %g requests a second and must have %g (added %t)", r.Method, r.Route, r.PerSecond, r.RequiredPerSecond, r.Added)
		}
		if r.Route == accesslog.LiveSocketRoute || r.PerSecond == 0 {
			continue
		}
		if e := planEntry(t, p, mixEntryName(r.Method, r.Route, "")); !within(e.PerSecond, r.PerSecond, 1e-9) {
			t.Errorf("replay-plan sends %s at %g requests a second, and plannedRoutes gives %g", e.Name, e.PerSecond, r.PerSecond)
		}
	}
	step, err := plan(stepPath, multiple...)
	if err != nil {
		t.Fatalf("a mix of the hour of the most writes, with no schedule: %v", err)
	}
	if step.Schedule != nil || step.Sessions != p.Sessions || len(step.Entries) != len(p.Entries) {
		t.Errorf("the step's plan has the schedule %+v, %d sessions and %d entries; want no schedule, %d and %d", step.Schedule, step.Sessions, len(step.Entries), p.Sessions, len(p.Entries))
	}
	for _, e := range p.Entries {
		if got := planEntry(t, step, e.Name).PerSecond; !within(got, e.PerSecond, 1e-9) {
			t.Errorf("%s is planned at %g a second in the step, want the hour's mean rate %g", e.Name, got, e.PerSecond)
		}
	}
	if _, err := plan(stepPath, shaped...); err == nil || !strings.Contains(err.Error(), "names no schedule") {
		t.Errorf("the step with a schedule: got %v, want it refused", err)
	}

	half, err := plan(path, append(slices.Clone(shaped), "-share", "0.5")...)
	if err != nil {
		t.Fatal(err)
	}
	if p.Share != 1 || half.Share != 0.5 || half.RateMultiple != p.RateMultiple || half.SessionMultiple != p.SessionMultiple {
		t.Errorf("the plans hold the shares %g and %g, and the multiples %g and %g; want 1 and 0.5 at the file's multiple", p.Share, half.Share, half.RateMultiple, half.SessionMultiple)
	}
	if half.Sessions != p.Sessions || half.Registered != p.Registered || half.LiveSockets != p.LiveSockets || half.DocSockets != p.DocSockets {
		t.Errorf("at a share of 0.5: %d sessions, %d registered, %d live and %d document sockets; want them whole", half.Sessions, half.Registered, half.LiveSockets, half.DocSockets)
	}
	if !within(p.PollsPerSecond, 2*agentsTestMultiple/3600, 1e-9) || !within(half.PollsPerSecond, p.PollsPerSecond/2, 1e-9) {
		t.Errorf("the answers polls come at %g a second and at %g at a share of 0.5, want 2 polls of the hour times the multiple, and half of it", p.PollsPerSecond, half.PollsPerSecond)
	}
	for _, e := range p.Entries {
		if got := planEntry(t, half, e.Name).PerSecond; !within(got, e.PerSecond/2, 1e-9) {
			t.Errorf("at a share of 0.5 %s is planned at %g a second, want half of %g", e.Name, got, e.PerSecond)
		}
	}
	factors := func(p mixPlanCounts) (out []float64) {
		for _, m := range p.Schedule.Minutes {
			out = append(out, m.Factor)
		}
		return out
	}
	if whole := factors(p); len(whole) != 3 || !slices.Equal(factors(half), whole) {
		t.Errorf("at a share of 0.5 the minutes' factors are %v, want the schedule's %v", factors(half), whole)
	}
	if _, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-share", "0.5"}); err == nil || !strings.Contains(err.Error(), "-share 0.5: -mix holds a capture (schema 1)") {
		t.Errorf("a capture at a share: got %v, want -share refused by name", err)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a share of 0":              {append(slices.Clone(shaped), "-share", "0"), "-share must be more than 0 and at most 1, not 0"},
		"a share under 0":           {append(slices.Clone(shaped), "-share", "-0.5"), "-share must be more than 0"},
		"a share over 1":            {append(slices.Clone(shaped), "-share", "1.01"), "-share must be more than 0"},
		"a share that is no number": {append(slices.Clone(shaped), "-share", "NaN"), "-share must be more than 0"},
		"another rate multiple":     {append(slices.Clone(shaped), "-rate-multiple", "10"), "give -rate-multiple 190.75"},
		"another session multiple":  {append(slices.Clone(shaped), "-session-multiple", "10"), "give -session-multiple 190.75"},
		"a registered multiple":     {append(slices.Clone(shaped), "-registered-session-multiple", "1"), "registers 2289 sessions"},
		"another hour":              {append(slices.Clone(shaped), "-mix-hour", "14"), "of the one hour 2026-11-30T22:00:00Z"},
		"no schedule":               {multiple, "-schedule is required"},
		"a phase":                   {append(slices.Clone(multiple), "-phase-copies", "1"), "replays the capture"},
	} {
		if _, err := plan(path, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a refusal holding %q", name, err, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		change func(*mixDocument)
		want   string
	}{
		"schema 3":                 {func(d *mixDocument) { d.Schema = 3 }, "has schema 3"},
		"schema 1 with the block":  {func(d *mixDocument) { d.Schema = mixSchema }, "holds the block agents"},
		"schema 2 without it":      {func(d *mixDocument) { d.Agents = nil }, "holds the block agents"},
		"requests of another hour": {func(d *mixDocument) { d.Routes[0].RequestsPerHour[3] = 1 }, "in hour 03"},
		"a changed in_hour":        {func(d *mixDocument) { d.Routes[0].InHour.Agents += 5 }, "its in_hour gives"},
		"another target":           {func(d *mixDocument) { d.Agents.Target++ }, "is not agents.target 22891"},
		"no version of the rules":  {func(d *mixDocument) { d.Agents.Page.Rules = "" }, "agents.page.rules"},
		"a refused route in the mix": {func(d *mixDocument) {
			r := newMixRouteTally(mixBasisCounter).mixRoute(mixKey{"GET", "/example/unknown"})
			r.RequestsPerDay, r.InHour = 101, &mixClientCounts{}
			d.Routes = append(d.Routes, r)
		}, "GET /example/unknown (101 a day)"},
		"a step with a schedule": {func(d *mixDocument) {
			d.Agents.ChosenBy, d.Agents.JudgedHour = mixChosenBySearches, agentsTestHour.Add(-time.Hour)
		}, "agents.schedule_sha256 names a schedule"},
		"a step of no judged hour": {func(d *mixDocument) {
			d.Agents.ChosenBy, d.Agents.ScheduleSHA256 = mixChosenByWrites, ""
		}, "agents.judged_hour 0001-01-01T00:00:00Z"},
		"a peak hour after a judged one": {func(d *mixDocument) { d.Agents.JudgedHour = d.Agents.Hour }, "agents.judged_hour 2026-11-30T22:00:00Z"},
		"an hour of another choice":      {func(d *mixDocument) { d.Agents.ChosenBy = "requests" }, `agents.chosen_by "requests" is not`},
	} {
		changed := readTestJSON[mixDocument](t, path)
		tc.change(&changed)
		if _, err := plan(writeTestJSON(t, "mix.json", changed), shaped...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a refusal holding %q", name, err, tc.want)
		}
	}
}

// TestAChangeOfTheMixAddsRequestsAndKeepsWhatIsRequired: plannedRoutes applies a run's changes as
// the replay does. An add raises its own route alone and marks it; a move takes the source under its
// required rate, which stays the file's. A route without a request in the hour gives an add the
// callers and the browsers of its day.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAChangeOfTheMixAddsRequestsAndKeepsWhatIsRequired(t *testing.T) {
	path := agentsMixFile(t)
	doc := readTestJSON[mixDocument](t, path)
	at := func(share float64, changes ...string) map[string]mixPlannedRoute {
		t.Helper()
		routes, err := doc.plannedRoutes(changes, share)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]mixPlannedRoute{}
		for _, r := range routes {
			out[r.Method+" "+r.Route] = r
		}
		return out
	}
	planned := func(changes ...string) map[string]mixPlannedRoute { return at(1, changes...) }
	const issue, events = "GET /api/v1/issues/{key}", "GET /api/v1/issues/{key}/events"
	before := planned()
	add := "add " + issue + "?exclude=artifacts like " + issue + " share=1"
	added := planned(add)
	for name, whole := range added {
		if got := at(0.5, add)[name]; !within(got.PerSecond, whole.PerSecond/2, 1e-9) || !within(got.RequiredPerSecond, whole.RequiredPerSecond/2, 1e-9) || got.Added != whole.Added {
			t.Errorf("at a share of 0.5, after the add, %s is %+v, want half of %+v", name, got, whole)
		}
	}
	for name, was := range before {
		want := was
		if name == issue {
			want.PerSecond, want.Added = 2*was.PerSecond, true
		}
		if got := added[name]; !within(got.PerSecond, want.PerSecond, 1e-9) || got.Added != want.Added || got.RequiredPerSecond != was.RequiredPerSecond {
			t.Errorf("after the add %s is %+v, want %+v", name, got, want)
		}
	}
	moved := planned("move 0.5 " + issue + " -> " + events)
	if got := moved[issue]; !within(got.PerSecond, before[issue].PerSecond/2, 1e-9) || got.RequiredPerSecond != before[issue].RequiredPerSecond || got.Added {
		t.Errorf("the move's source is %+v, want half of %+v's rate and all it must have", got, before[issue])
	}
	if got := moved[events]; !within(got.PerSecond, before[events].PerSecond+before[issue].PerSecond/2, 1e-9) || got.RequiredPerSecond != before[events].RequiredPerSecond || !got.Added {
		t.Errorf("the move's target is %+v, was %+v", got, before[events])
	}
	for change, want := range map[string]string{"add nothing": "it is neither an add", "add " + events + " like GET /api/v1/absent share=1": "is no entry of the mix"} {
		if _, err := doc.plannedRoutes([]string{change}, 1); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("plannedRoutes of %q: got %v, want a refusal holding %q", change, err, want)
		}
	}
	capture, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capture.plannedRoutes(nil, 1); err == nil || !strings.Contains(err.Error(), "holds no load by agents") {
		t.Errorf("plannedRoutes of a capture: got %v, want a refusal", err)
	}

	schedule, err := readMixSchedule(mixScheduleFixture)
	if err != nil {
		t.Fatal(err)
	}
	const priorities = "GET /api/v1/priorities"
	s, err := newMixSetup(mixReplayOptions{mixPath: path, copyPath: copyFixtureFile, rate: agentsTestMultiple, sessions: agentsTestMultiple, hour: "22", rngSeed: 1,
		schedule: schedule, changes: []string{"add " + priorities + " like " + issue + " callers=user share=2"}}, dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	e := s.entry(priorities)
	if e == nil || !within(e.total, 2*4*10/3600.0, 1e-9) || !slices.Equal(e.kinds, []string{mixPersonKind}) || !within(e.browserDraw, 1, 1e-9) {
		t.Errorf("the added polls of the priorities are %+v, want twice the issue read's 40 browser requests, all by people", e)
	}
	s.opt.share = 0.5
	if rec := newMixRun(s, newLogger("test", io.Discard)).record(nil, nil, nil, mixSocketCounts{}); rec.Share != 0.5 || rec.RateMultiple != agentsTestMultiple {
		t.Errorf("the run's record holds the share %g at the multiple %g, want 0.5 at the file's", rec.Share, rec.RateMultiple)
	}
}

// TestTheMixByAgentsRefusesInputsThatDoNotFit: each input that would set a wrong load is refused by
// name, and the flag that accepts an absent client passes that one alone. One request of a judged
// route in the hour sets its rate, in place of the mean day.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheMixByAgentsRefusesInputsThatDoNotFit(t *testing.T) {
	in := newAgentsTestInputs(t)
	nextDay := readTestJSON[mixDocument](t, in.capturePath)
	nextDay.Source.From, nextDay.Source.To = nextDay.Source.From.Add(24*time.Hour), nextDay.Source.To.Add(24*time.Hour)
	nextPath := writeTestJSON(t, "mix-next.json", nextDay)
	_, nextSHA256, err := readMixCapture("-capture", nextPath)
	if err != nil {
		t.Fatal(err)
	}
	cut := readTestJSON[mixHourDocument](t, in.hourPath)
	cut.Source.Complete = false
	derived, err := in.derive(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	search := func(w *mixWeek) *mixWeekRoute {
		return &w.Routes[slices.IndexFunc(w.Routes, func(r mixWeekRoute) bool { return r.Route == "/api/v1/search" })]
	}
	for name, tc := range map[string]struct {
		change func(*mixWeek)
		extra  []string
		want   string
	}{
		"an hour count of another hour":         {func(w *mixWeek) { w.PeakHour = w.Hours[0].Hour }, nil, "counts the hour 2026-11-30T22:00:00Z, and the peak hour of -week is 2026-11-30T21:00:00Z"},
		"another hour of an older week file":    {func(w *mixWeek) { w.PeakHour = w.Hours[0].Hour }, []string{"-schedule", ""}, "run loadgen mix-week again"},
		"a schedule for a step's hour":          {func(w *mixWeek) { stepOf(w, mixChosenByWrites) }, nil, "its mix is sent at the hour's mean rate; leave -schedule out"},
		"the peak hour without its schedule":    {nil, []string{"-schedule", ""}, "-schedule is required"},
		"a cut hour count":                      {nil, []string{"-hour-count", writeTestJSON(t, "hour.json", cut)}, "is not complete"},
		"a capture that the week does not name": {func(w *mixWeek) { w.CaptureSHA256 = []string{nextSHA256} }, nil, "is no capture that -week was made from"},
		"a capture of another day":              {func(w *mixWeek) { w.CaptureSHA256 = []string{nextSHA256} }, []string{"-capture", nextPath}, "no -capture is of the day"},
		"a load by agents as a capture":         {nil, []string{"-capture", derived}, "a load by agents"},
		"an absent client":                      {func(w *mixWeek) { w.Once = append(w.Once, "example-absent") }, []string{"-once", "example-absent"}, "-once example-absent: -hour-count holds no request"},
		"a client that the week did not name":   {nil, []string{"-once", "example-absent"}, "-week was made with"},
		"an agent's client counted once":        {nil, []string{"-once", "dispatch"}, "belong to the group agents"},
		"a multiple that misses the target":     {func(w *mixWeek) { w.Hours[1].Connected = 18000 }, nil, "is 22891 sessions, not -target 22890"},
		"a judged route without a request":      {func(w *mixWeek) { search(w).MeanDay = mixWeekMean{} }, nil, "GET /api/v1/search is judged alone"},
		"an unknown judged route":               {nil, []string{"-judged-route", "GET /api/v1/absent"}, `-judged-route "GET /api/v1/absent"`},
		"no version of the rules":               {nil, []string{"-rules-version", ""}, "-rules-version is required"},
		"an hour that chose nothing": {func(w *mixWeek) {
			w.PeakHour, w.MostWritesHour, w.MostSearchesHour = agentsTestHour.Add(-time.Hour), agentsTestHour.Add(-2*time.Hour), agentsTestHour.Add(-3*time.Hour)
			w.Hours = append(w.Hours, mixWeekHour{Hour: w.MostWritesHour, Counted: true}, mixWeekHour{Hour: w.MostSearchesHour, Counted: true})
		}, nil, "is 2026-11-30T21:00:00Z; the hour in which its agents write most is 2026-11-30T20:00:00Z; the hour in which they search most is 2026-11-30T19:00:00Z"},
	} {
		if _, err := in.derive(t, tc.change, tc.extra...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a refusal holding %q", name, err, tc.want)
		}
	}
	absent := func(w *mixWeek) { w.Once = append(w.Once, "example-absent") }
	if _, err := in.derive(t, absent, "-once", "example-absent", "-accept-absent-once"); err != nil {
		t.Errorf("-accept-absent-once: %v", err)
	}

	path, err := in.derive(t, func(w *mixWeek) { search(w).PeakRequests = 1 })
	if err != nil {
		t.Fatal(err)
	}
	r := agentsMixRoute(t, readTestJSON[mixDocument](t, path), "GET /api/v1/search")
	if *r.InHour != (mixClientCounts{Agents: 1}) || r.Basis != mixBasisCounter {
		t.Errorf("a judged route with one request in the hour has in_hour %+v (%s), want that one request", *r.InHour, r.Basis)
	}
}

// TestMixFetchCountsAWholeHourByClient: -whole-hour counts every line of the hour by the client that
// sent it, and the sockets open in the hour from the closes of the 36 hours after it, and with the
// week's file its minutes. A page that is not read, or lines far from the counter, leaves a file
// that mix-agents refuses.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestMixFetchCountsAWholeHourByClient(t *testing.T) {
	read := func(logging *fakeLogging) (mixHourDocument, string, error) {
		dir := t.TempDir()
		err := mixFetchOf(t, dir, logging, "-whole-hour", agentsTestHour.Format(time.RFC3339))
		path := filepath.Join(dir, "mix-hour-2026-11-30T22.json")
		return readTestJSON[mixHourDocument](t, path), path, err
	}
	doc, path, err := read(agentsTestLogging(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := readMixHour(path); err != nil {
		t.Error(err)
	}
	if doc.Requests != 15 || !doc.Source.Complete || !doc.Hour.Equal(agentsTestHour) {
		t.Errorf("the hour %s has %g requests (complete %t), want the 15 lines from 22:00Z to 23:00Z", doc.Hour, doc.Requests, doc.Source.Complete)
	}
	i := slices.IndexFunc(doc.Routes, func(r mixHourRoute) bool { return r.Route == "/api/v1/issues/{key}" })
	if i < 0 {
		t.Fatalf("the hour holds no issue read: %+v", doc.Routes)
	}
	var clients []string
	for _, c := range doc.Routes[i].Clients {
		clients = append(clients, fmt.Sprintf("%s %g %g %v", c.Client, c.Requests, c.Statuses["2xx"], sortedKeys(c.CallerKinds)))
	}
	if want := []string{"Chrome 2 2 [user]", "dispatch (@sjawhar/pi-envoy) 4 4 [token]", "example-poller 2 2 [shared-token]"}; !slices.Equal(clients, want) {
		t.Errorf("the issue read's clients %q, want %q", clients, want)
	}
	open := map[string]float64{}
	for _, s := range doc.Sockets {
		for _, c := range s.Clients {
			open[s.Route+" "+c.Client] = c.MeanOpen
		}
	}
	for name, want := range map[string]float64{"/ws/live Chrome": 0.5, "/ws/live pi-envoy": 1, mixDocSocketRoute + " Chrome": 1} {
		if math.Abs(open[name]-want) > 1e-6 {
			t.Errorf("%s has %g sockets open on average, want %g of %v", name, open[name], want, open)
		}
	}

	listed := agentsTestLogging(t)
	for i, line := range []map[string]string{
		{"path": "/api/v1/issues/FIXT-2", "bytes": "10000"},
		{"path": "/api/v1/issues/FIXT-2", "bytes": "30000", "user_agent": "curl/8.5.0"},
		{"path": "/api/v1/issues/FIXT-3", "bytes": "6000", "user_agent": "Python-urllib/3.12"},
		{"path": "/api/v1/issues/FIXT-4", "bytes": "1500", "user_agent": "curl/8.5.0"},
		{"path": "/api/v1/issues/FIXT-5", "bytes": "90", "status": "404", "user_agent": "curl/8.5.0"},
		{"route": "/api/v1/issues/{key}/artifacts/{slug}", "path": "/api/v1/issues/FIXT-1/artifacts/release-notes", "bytes": "700"},
		{"route": agentsTestPolls, "path": agentsTestPolls, "bytes": "158"},
		{"route": agentsTestPolls, "path": agentsTestPolls, "bytes": "200"},
		{"route": agentsTestPolls, "path": agentsTestPolls, "bytes": "201"},
		{"route": agentsTestPolls, "path": agentsTestPolls, "bytes": "1878"},
		{"route": agentsTestPolls, "path": agentsTestPolls, "bytes": "90", "status": "404"},
	} {
		listed.entries = append(listed.entries, lineWith(t, "issue-read", agentsTestHour.Add(12*time.Minute+time.Duration(i)*time.Second), line))
	}
	if _, path, err = read(listed); err != nil {
		t.Fatal(err)
	}
	itemsBeside := func(path string) string { return filepath.Join(filepath.Dir(path), "mix-items-2026-11-30T22.json") }
	items, err := readMixItems(itemsBeside(path))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(itemsBeside(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the items' file has the mode %v, want it readable by its owner alone", info.Mode())
	}
	if polls := items.doc.AnsweredPolls; polls == nil || *polls != (mixAnsweredPolls{OverBytes: 200, Share: 0.3333}) {
		t.Errorf("the items hold the answered polls as %+v, want two of the six answers over 200 bytes", polls)
	}
	if items.doc.Lines != 26 || !items.doc.Hour.Equal(agentsTestHour) || items.doc.NoGzip == nil || items.doc.NoGzip.Ratio != 3 || !items.doc.NoGzip.AsSent {
		t.Errorf("the items are of %d lines of %s with the ratio %+v, want the hour's 26, sizes as sent and the 3 of the issue that both kinds of client read", items.doc.Lines, items.doc.Hour, items.doc.NoGzip)
	}
	for route, want := range map[string]struct {
		answers mixItemAnswers
		plain   float64
		items   string
	}{
		"/api/v1/issues/{key}": {mixItemAnswers{Lines: 12, P50: 10954, P90: 10954, P95: 30000}, 0.3077,
			`[[["FIXT-1"],8,10954,0],[["FIXT-2"],2,10000,1],[["FIXT-3"],1,6000,1],[["FIXT-4"],1,1500,1],[["FIXT-5"],1,null,1]]`},
		"/api/v1/issues/{key}/artifacts/{slug}": {mixItemAnswers{Lines: 1, P50: 700, P90: 700, P95: 700}, 0, `[[["FIXT-1","release-notes"],1,700,0]]`},
	} {
		got := items.routes[mixKey{http.MethodGet, route}]
		if got == nil {
			t.Fatalf("the items' file lacks GET %s", route)
		}
		if b, err := json.Marshal(got.Items); err != nil || string(b) != want.items || got.Answers != want.answers || got.Plain != want.plain {
			t.Errorf("GET %s has the items %s, the answers %+v and the share %g without gzip (%v), want %s, %+v and %g", route, b, got.Answers, got.Plain, err, want.items, want.answers, want.plain)
		}
	}

	dir, week := t.TempDir(), agentsTestWeek("")
	withWeek := func() error {
		return mixFetchOf(t, dir, agentsTestLogging(t), "-whole-hour", agentsTestHour.Format(time.RFC3339), "-week", writeTestJSON(t, "week.json", week))
	}
	if err := withWeek(); err != nil {
		t.Fatal(err)
	}
	if schedule, err := readMixSchedule(filepath.Join(dir, "schedule-2026-11-30T22.json")); err != nil || schedule.doc.Total != 15 {
		t.Errorf("with the week's file the hour's schedule is %+v (%v), want its 15 lines by minute", schedule, err)
	}
	for _, by := range []string{mixChosenByWrites, mixChosenBySearches} {
		week = agentsTestWeek("")
		stepOf(&week, by)
		out := []mixWeekMinute{{Minute: 5, Why: "no listener answered"}}
		if by == mixChosenByWrites {
			week.MostWritesOut = out
		} else {
			week.MostSearchesOut = out
		}
		if err := withWeek(); err != nil {
			t.Fatalf("the hour chosen by %s: %v", by, err)
		}
		if schedule, err := readMixSchedule(filepath.Join(dir, "schedule-2026-11-30T22.json")); err != nil || !slices.Equal(schedule.doc.Filled, []mixScheduleFilled{{Minute: 5, Count: 4, Why: "no listener answered"}}) {
			t.Errorf("the schedule of the hour chosen by %s is %+v (%v), want its own minute 5 filled", by, schedule, err)
		}
	}
	week = agentsTestWeek("")
	week.PeakHour = week.Hours[0].Hour
	if err := withWeek(); err == nil || !strings.Contains(err.Error(), "the peak hour of -week is 2026-11-30T21:00:00Z") || !strings.Contains(err.Error(), "run loadgen mix-week again") {
		t.Errorf("with an older week of another peak hour mix-fetch returned %v, want it refused, naming mix-week", err)
	}
	stepOf(&week, mixChosenByWrites)
	week.MostWritesHour = week.PeakHour
	if err := withWeek(); err == nil || strings.Count(err.Error(), "is 2026-11-30T21:00:00Z") != 3 {
		t.Errorf("with a week whose three hours are another mix-fetch returned %v, want it refused, naming the three", err)
	}

	unread := agentsTestLogging(t)
	unread.maxPage = 4
	unread.fail = func(filter string, page int) bool {
		return filter == requestFilter+" "+timeFilter(agentsTestHour, agentsTestHour.Add(time.Hour)) && page == 3
	}
	_, path, err = read(unread)
	if err == nil || !strings.Contains(err.Error(), "of hour 2026-11-30T22:00:00Z: page 3 was not read") {
		t.Errorf("with page 3 unread mix-fetch returned %v, want an error naming the hour and the page", err)
	}
	if _, _, err := readMixHour(path); err == nil || !strings.Contains(err.Error(), "is not complete") {
		t.Errorf("the count of an hour with an unread page: got %v, want it refused", err)
	}
	if _, err := readMixItems(itemsBeside(path)); err == nil || !strings.Contains(err.Error(), "is not complete") {
		t.Errorf("the items of an hour with an unread page: got %v, want them refused", err)
	}

	thinned := countedLines(t, [2]time.Time{agentsTestHour, agentsTestHour.Add(time.Hour)})
	thinned.lost = func(at time.Time) bool { return at.Second()%4 == 0 }
	if _, path, err = read(thinned); err == nil || !strings.Contains(err.Error(), "of the request counter") {
		t.Errorf("with a quarter of the hour's lines lost mix-fetch returned %v, want an error naming the counter", err)
	}
	if _, _, err := readMixHour(path); err == nil || !strings.Contains(err.Error(), "is not complete") {
		t.Errorf("the count of an hour with a quarter of its lines lost: got %v, want it refused", err)
	}
}

// TestTheWebhookSenderFollowsTheMixByAgents: the deliveries of a window of a load by agents come at
// its multiple in its hour; another multiple, the day's mean, another hour and the phase's copies
// are refused before a file of the copy is read. At a share of the load the sender makes that share
// of the deliveries and records it; a capture takes no share.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestTheWebhookSenderFollowsTheMixByAgents(t *testing.T) {
	path := agentsMixFile(t)
	rates := writeTestJSON(t, "rates.json", webhookRates{From: mixTestFrom, To: mixTestFrom.Add(24 * time.Hour), Source: "the listener's identity lines",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 24, Hours: mixHours{22: 24}}}})
	dir := t.TempDir()
	send := func(args ...string) error {
		return runWebhooks(append([]string{"-listener", "http://127.0.0.1:1/webhook/github", "-secret-file", writeTestJSON(t, "secret", "s"),
			"-rates", rates, "-mix", path, "-heads", filepath.Join(dir, "no-heads.json"), "-copy", copyFixtureFile, "-duration", "1s",
			"-out", filepath.Join(dir, "webhooks.json")}, args...))
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"another multiple":       {[]string{"-hour", "22", "-rate-multiple", "10"}, "give -rate-multiple 190.75"},
		"the day's mean":         {[]string{"-hour", "day", "-rate-multiple", "190.75"}, "-hour day: -mix holds a load by agents of the one hour"},
		"another hour":           {[]string{"-hour", "14", "-rate-multiple", "190.75"}, "-hour 14: -mix holds a load by agents of the one hour"},
		"the phase's copies":     {[]string{"-hour", "22", "-phase-copies", "1"}, "replays the capture"},
		"a share over 1":         {[]string{"-hour", "22", "-rate-multiple", "190.75", "-share", "2"}, "-share must be more than 0"},
		"a capture at a share":   {[]string{"-hour", "22", "-mix", mixFixtureFile, "-share", "0.5"}, "-share 0.5: -mix holds a capture (schema 1)"},
		"its hour and multiple":  {[]string{"-hour", "22", "-rate-multiple", "190.75"}, "no-heads.json"},
		"its peak hour, by name": {[]string{"-hour", "peak", "-rate-multiple", "190.75"}, "no-heads.json"},
	} {
		if err := send(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error holding %q", name, err, tc.want)
		}
	}

	listener := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer listener.Close()
	const wholePerSecond = 1000
	busy := writeTestJSON(t, "busy.json", webhookRates{From: mixTestFrom, To: mixTestFrom.Add(24 * time.Hour), Source: "the listener's identity lines",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 18_873, Hours: mixHours{22: wholePerSecond * 3600 / agentsTestMultiple}}}})
	heads := agentsTestHeads(t)
	made := func(share string) (float64, float64) {
		t.Helper()
		out := filepath.Join(dir, "webhooks-"+share+".json")
		if err := send("-listener", listener.URL, "-rates", busy, "-heads", heads, "-duration", "300ms", "-hour", "22", "-rate-multiple", "190.75", "-share", share, "-out", out); err != nil {
			t.Fatal(err)
		}
		rec := readTestJSON[webhooksSummary](t, out)
		return float64(rec.Deliveries + rec.Dropped), rec.Share
	}
	whole, wholeShare := made("1")
	half, halfShare := made("0.5")
	if wholeShare != 1 || halfShare != 0.5 || math.Abs(half/whole-0.5) > 0.15 {
		t.Errorf("the sender made %g deliveries at the share %g and %g at the share %g, want about half as many, each record with its share", whole, wholeShare, half, halfShare)
	}
}

func agentsTestHeads(t *testing.T) string {
	t.Helper()
	return writeTestJSON(t, "heads.json", seededHeads{Multiple: 2, Written: 2, Heads: []prHead{
		{Repo: "acme/widgets", Number: 1, SHA: strings.Repeat("a", 40), State: "open", IssueKey: "FIXT-1"},
		{Repo: "acme/widgets", Number: 2, SHA: strings.Repeat("b", 40), State: "open", IssueKey: "FIXT-401"}}})
}

//nolint:paralleltest // it sends a SIGTERM to its own process
func TestATermEndsTheSenderBeforeItsPlannedEndWithItsRecord(t *testing.T) {
	held := make(chan os.Signal, 1)
	signal.Notify(held, syscall.SIGTERM)
	defer signal.Stop(held)
	var once sync.Once
	listener := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		once.Do(func() { _ = syscall.Kill(os.Getpid(), syscall.SIGTERM) })
	}))
	defer listener.Close()
	const planned = 15 * time.Second
	rates := writeTestJSON(t, "rates.json", webhookRates{From: mixTestFrom, To: mixTestFrom.Add(24 * time.Hour), Source: "the listener's identity lines",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: 72_000, Hours: mixHours{22: 72_000}}}})
	out := filepath.Join(t.TempDir(), webhooksFile)
	if err := runWebhooks([]string{"-listener", listener.URL, "-secret-file", writeTestJSON(t, "secret", "s"), "-rates", rates, "-mix", mixFixtureFile,
		"-heads", agentsTestHeads(t), "-copy", copyFixtureFile, "-duration", planned.String(), "-hour", "22", "-out", out}); err != nil {
		t.Fatal(err)
	}
	rec := readTestJSON[webhooksSummary](t, out)
	if rec.EndedBy != webhooksEndedByStop || !rec.PlannedEnd.Equal(rec.Started.Add(planned)) || !rec.Ended.Before(rec.PlannedEnd) || rec.PlannedRate != 20 {
		t.Errorf("the sender ended at %s by its %q with the planned end %s at %g a second, want it ended by its stop before its planned end, %s after %s at 20 a second",
			rec.Ended, rec.EndedBy, rec.PlannedEnd, rec.PlannedRate, planned, rec.Started)
	}
	sent := 0
	for _, m := range rec.Minutes {
		sent += m.Sent
	}
	if rec.Deliveries == 0 || rec.Answered["200"] != rec.Deliveries || sent != rec.Deliveries {
		t.Errorf("the stopped sender records %d deliveries, %v answered and %d sent in its minutes, want the same number in each", rec.Deliveries, rec.Answered, sent)
	}
}

//nolint:paralleltest // it sends a SIGTERM to its own process
func TestTheSenderOutlivesAWarmUpThatEndsEarlyAndOneThatRunsToItsLimit(t *testing.T) {
	held := make(chan os.Signal, 1)
	signal.Notify(held, syscall.SIGTERM)
	defer signal.Stop(held)
	const limit, window, perSecond = 3 * time.Second, 2 * time.Second, 200
	rates := writeTestJSON(t, "rates.json", webhookRates{From: mixTestFrom, To: mixTestFrom.Add(24 * time.Hour), Source: "the listener's identity lines",
		Deliveries: []webhookRate{{Event: "check_run", Action: "completed", Count: perSecond * 3600, Hours: mixHours{22: perSecond * 3600}}}})
	for name, warmup := range map[string]time.Duration{"it ends early": time.Second, "it runs to its limit": limit} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			meta, out := filepath.Join(dir, "meta.json"), filepath.Join(dir, webhooksFile)
			var opened, closed time.Time
			replay := sync.OnceFunc(func() {
				go func() {
					time.Sleep(warmup)
					opened = time.Now().UTC()
					closed = opened.Add(window)
					if err := writeIndentedJSON(meta, metaFile{WindowStart: opened, WindowEnd: closed}); err != nil {
						t.Error(err)
					}
					time.Sleep(window + 200*time.Millisecond)
					_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				}()
			})
			listener := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { replay() }))
			defer listener.Close()
			if err := runWebhooks([]string{"-listener", listener.URL, "-secret-file", writeTestJSON(t, "secret", "s"), "-rates", rates, "-mix", mixFixtureFile,
				"-heads", agentsTestHeads(t), "-copy", copyFixtureFile, "-duration", (limit + window + 30*time.Second).String(), "-hour", "22", "-meta", meta, "-out", out}); err != nil {
				t.Fatal(err)
			}
			rec := readTestJSON[webhooksSummary](t, out)
			if rec.EndedBy != webhooksEndedByStop || rec.Warmup == nil || rec.Window == nil {
				t.Fatalf("the sender ended by its %q with the warm-up %+v and the window %+v, want it stopped after the window with a count of each", rec.EndedBy, rec.Warmup, rec.Window)
			}
			edge, end := opened.Truncate(time.Second), closed.Truncate(time.Second)
			if !rec.Warmup.To.Equal(edge) || !rec.Window.From.Equal(edge) || !rec.Window.To.Equal(end) || !rec.Ended.After(closed) {
				t.Errorf("the warm-up is counted to %s and the window from %s to %s, and the sender ended at %s, want the run's window from %s to %s and the end after it",
					rec.Warmup.To, rec.Window.From, rec.Window.To, rec.Ended, edge, end)
			}
			if rec.Warmup.Sent == 0 || math.Abs(rec.Window.SentPerSecond/rec.PlannedRate-1) > 0.5 {
				t.Errorf("the sender sent %d in the warm-up and %g a second in the window, want some in the first and about its planned %g a second in the second",
					rec.Warmup.Sent, rec.Window.SentPerSecond, rec.PlannedRate)
			}
		})
	}
}

// TestTheClientsOfALoadByAgentsAreInFiveGroups: browsers and the named client scale by numbers of
// their own, and every client that no list names counts as an agent's.
func TestTheClientsOfALoadByAgentsAreInFiveGroups(t *testing.T) {
	t.Parallel()
	groups := map[string][]string{
		mixGroupAgents:   {agentsTestCLI, "pi-envoy/21.41.1", "claude-envoy/1.0", "codex-envoy/1.0", "dispatch/21.41.1"},
		mixGroupDaemon:   {"legion-daemon/1.0"},
		mixGroupUnknown:  {"", "Python-urllib/3.14", "Bun/1.4.4", "example-poller-two/1.0"},
		mixGroupBrowsers: {agentsTestBrowser, "Mozilla/5.0 (compatible)"},
		mixGroupOnce:     {agentsTestPoller, agentsTestPoller + "/2.0 (linux)"},
	}
	for want, agents := range groups {
		for _, header := range agents {
			if got := mixClientGroup(mixAgent{Product: parseUserAgent(header).Product}, []string{agentsTestPoller}); got != want {
				t.Errorf("%q is in the group %s, want %s", header, got, want)
			}
		}
	}
}
