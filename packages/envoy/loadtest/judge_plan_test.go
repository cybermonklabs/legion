package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	busyRoute    = "/api/v1/issues/{key}"
	smallRoute   = "/api/v1/issues/{key}/comments"
	rareRoute    = "/api/v1/issues/{key}/references"
	searchRoute  = "/api/v1/search"
	addedRoute   = "/api/v2/issues/{key}"
	addedByHalf  = "add GET /api/v2/issues/{key} like GET /api/v1/issues/{key} share=0.5"
	busyLine     = "load.route.GET " + busyRoute
	smallLine    = "load.route.GET " + smallRoute
	rareLine     = "load.route.GET " + rareRoute
	searchLine   = "load.route.GET " + searchRoute
	addedLine    = "load.route.GET " + addedRoute
	liveLine     = "load.open_sockets.GET " + accesslog.LiveSocketRoute
	docLine      = "load.open_sockets.GET " + mixDocSocketRoute
	opensLine    = "load.socket_opens.GET " + accesslog.LiveSocketRoute
	docOpensLine = "load.socket_opens.GET " + mixDocSocketRoute
)

func plannedMixRoute(route string, perHour float64) mixRoute {
	class := classifyRoute("GET", route)
	r := mixRoute{Method: "GET", Route: route, Family: class.Family, Kind: class.Kind, RequestsPerDay: perHour * 24, Basis: "counter",
		InHour: &mixClientCounts{Agents: perHour}, CallerKinds: map[string]float64{accesslog.KindSession: perHour}, UserAgents: []mixAgent{{Product: "pi-envoy", Requests: perHour}}}
	r.RequestsPerHour[winStart.UTC().Hour()] = perHour
	return r
}

// The request lines and the mix name a person by the login, and nothing that leaves the runner does.
func TestTheJobsLogAndTheReportHoldNoLogin(t *testing.T) {
	t.Parallel()
	dir := stepWithPodLines(t, map[string][]string{finalLogPrefix + "pod" + finalLogSuffix: {
		`time=2026-12-01T12:00:05.498Z level=INFO msg="dispatch: request" method=GET route=/api/v1/people/{login}/nodes path=/api/v1/people/` + plantedLogin +
			`/nodes caller_kind=user caller=` + plantedLogin + ` host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=10 bytes=10954 db_ms=21 db_calls=13 db_wait_ms=0 roster_wait_ms=0`}})
	drove := agentsMix(10)
	people := plannedMixRoute("/api/v1/people/{login}/nodes", 360)
	people.Keys = []mixKeySpread{{Hole: "login", Top: []mixKeyWeight{{Key: plantedLogin, Weight: 1}}, Distinct: 1}}
	drove.Routes = append(drove.Routes, people)
	mix := filepath.Join(dir, "mix-2026-11-30.json")
	writeJudgeStepJSON(t, dir, filepath.Base(mix), drove)
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatal(err)
	}

	_, sha, err := readMixDocument(mix)
	if err != nil {
		t.Fatal(err)
	}
	fetched, kept := t.TempDir(), 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		text, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if stepFileKeptBack("steps/tenfold/"+e.Name()) != "" {
			if bytes.Contains(text, []byte(plantedLogin)) {
				kept++
			}
			continue
		}
		if err := os.WriteFile(filepath.Join(fetched, e.Name()), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if kept != 2 {
		t.Fatalf("%d of the files that stay in the runner hold the login, want the pod's log and the mix, or this test shows nothing", kept)
	}
	plan, err := readMixPlan(fetched, "")
	if err != nil || plan.Name != judgedMixFile || plan.SHA256 != sha {
		t.Fatalf("from the Job's log the judge reads the mix %+v (%v), want %s with the SHA-256 of the file that the run drove, %s", plan, err, judgedMixFile, sha)
	}
	planned := func(doc mixDocument) string {
		routes, err := doc.plannedRoutes(nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		closes, err := doc.plannedCloses(nil, 1)
		return fmt.Sprintf("%+v %v %v", routes, closes, err)
	}
	if got, want := planned(plan.Doc), planned(drove); got != want {
		t.Errorf("the judge's copy of the mix plans\n%s\nwant, as the file that the run drove,\n%s", got, want)
	}
	if _, _, err := readMixFile(filepath.Join(fetched, judgedMixFile)); err == nil || !strings.Contains(err.Error(), "the judge's copy of a mix") {
		t.Errorf("a replay takes the judge's copy of a mix, with the error %v", err)
	}
	if err := os.WriteFile(filepath.Join(fetched, reportMarkdownFile), []byte(reportOfStep(t, dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	holdNoLogin(t, fetched)
}

func agentsMix(multiple float64) mixDocument {
	day := winStart.Truncate(24 * time.Hour)
	return mixDocument{Schema: mixAgentsSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: day, To: day.Add(24 * time.Hour), Complete: true},
		Agents: &mixAgents{Target: tenfoldLiveSessions, Connected: tenfoldLiveSessions / multiple, Multiple: multiple, Registered: tenfoldRegisteredSessions, Hour: winStart,
			DBMsPerAgent: 120, MostRequestsHour: winStart.Add(time.Hour), Page: mixAgentsPage{Rules: "4", Rates: "7"},
			Groups: []mixAgentGroup{{Name: "agents", RequestsInHour: 36_560, PlannedPerSecond: 101.5, PlannedShare: 1}},
			Days: []mixWeekDay{{Day: day, Counted: true, CounterMinutes: 1440, ConnectedMinutes: 1440, Connected: 2289},
				{Day: day.Add(24 * time.Hour), Why: []string{"down for 11 minutes"}, DownMinutes: 11}},
			Hours: []mixWeekHour{{Hour: winStart, Counted: true, DBMsPerAgent: 120}, {Hour: winStart.Add(time.Hour), Counted: true, DBMsPerAgent: 100},
				{Hour: winStart.Add(2 * time.Hour), Why: []string{"down for 4 minutes"}, DBMsPerAgent: 200}},
			Sockets: []mixAgentSocket{{Method: "GET", Route: accesslog.LiveSocketRoute, MustHave: 50, InHour: mixClientCounts{Agents: 4, Browsers: 1}},
				{Method: "GET", Route: mixDocSocketRoute, MustHave: 200, InHour: mixClientCounts{Browsers: 20}}},
			SearchErrors: mixSearchErrors{Hour: mixErrorShare{Requests: 2000, FiveXX: 1, Share: 0.0005}, MeanDay: mixErrorShare{Requests: 62_000, FiveXX: 93, Share: 0.0015}},
			NoAddress:    []mixNoAddress{{Route: "unmatched", InHour: mixClientCounts{Agents: 720}, PerSecond: 2}},
			Closes:       &mixCloses{Share: 0.08, Source: mixClosesGiven}},
		Routes: []mixRoute{plannedMixRoute(busyRoute, 36_000), plannedMixRoute(smallRoute, 100), plannedMixRoute(rareRoute, 0.5),
			plannedMixRoute(accesslog.LiveSocketRoute, 100), plannedMixRoute(searchRoute, 360)},
		Sockets: []mixSocket{{Route: accesslog.LiveSocketRoute, MeanConcurrent: 50 / multiple}, {Route: mixDocSocketRoute, MeanConcurrent: 200 / multiple}}}
}

func chooseStepsHour(a *mixAgents, by string) {
	a.ChosenBy, a.JudgedHour = by, winStart.Add(time.Hour-3*24*time.Hour)
	a.Hours[1].DBMsPerAgent = 130
	a.Hours[0].WritesPerAgent, a.Hours[1].WritesPerAgent, a.Hours[2].WritesPerAgent = 4, 3, 9
	a.Hours[0].SearchesPerAgent, a.Hours[1].SearchesPerAgent, a.Hours[2].SearchesPerAgent = 6, 5, 9
}

func withPlan(in judgeInput) judgeInput {
	load := *in.Load
	load.MixSHA256, load.RateMultiple, load.Share, load.SessionMultiple = "planned", 10, 1, 10
	load.SocketsMean = map[string]float64{accesslog.LiveSocketRoute: 50, mixDocSocketRoute: 200}
	in.Load, in.Plan = &load, &mixPlanFile{Name: "mix-agents.json", SHA256: "planned", Doc: agentsMix(10)}
	in.Entries = nil
	for route, sent := range map[string]int64{busyRoute: 360_000, smallRoute: 1000, rareRoute: 5, accesslog.LiveSocketRoute: 1000, searchRoute: 3600} {
		in.Entries = append(in.Entries, replayEntryCounts{Entry: "GET " + route, Method: "GET", Route: route, Offered: sent, Sent: sent})
	}
	return withEvenCalls(in)
}

func withSent(in judgeInput, route string, sent int64) judgeInput {
	in.Entries = slices.Clone(in.Entries)
	for i := range in.Entries {
		if in.Entries[i].Route == route {
			in.Entries[i].Sent = sent
		}
	}
	return in
}

func withoutEntry(in judgeInput, route string) judgeInput {
	in.Entries = slices.DeleteFunc(slices.Clone(in.Entries), func(e replayEntryCounts) bool { return e.Route == route })
	return in
}

func failedLoadLines(in judgeInput) []string {
	var failed []string
	for _, m := range runJudgeMeasures(in) {
		if m.Gated && m.State == measureFail && strings.HasPrefix(m.ID, "load.") {
			failed = append(failed, m.ID)
		}
	}
	return failed
}

func TestARouteIsHeldToItsOwnPlannedCount(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, route string
		sent        int64
		failed      []string
	}{
		{"every route at its plan", busyRoute, 360_000, nil},
		{"94% of 360,000, under 360,000 - 4 x 600 = 357,600", busyRoute, 338_400, []string{busyLine}},
		{"one under 357,600", busyRoute, 357_599, []string{busyLine}},
		{"one over 357,600", busyRoute, 357_601, nil},
		{"94% of 1,000, over 1,000 - 4 x 31.6 = 873.5", smallRoute, 940, nil},
		{"873 of 1,000", smallRoute, 873, []string{smallLine}},
		{"874 of 1,000", smallRoute, 874, nil},
		{"2 of 5", rareRoute, 2, nil},
		{"none of 5, where 5 - 4 x 2.2 is under 0", rareRoute, 0, nil},
	} {
		if failed := failedLoadLines(withSent(tenfoldLoad(), c.route, c.sent)); !slices.Equal(failed, c.failed) {
			t.Errorf("%s: the failed load lines are %v, want %v", c.name, failed, c.failed)
		}
	}
	offered := withSent(tenfoldLoad(), busyRoute, 338_400)
	m := measureByID(t, runJudgeMeasures(offered), busyLine)
	if m.Value == nil || *m.Value != 338_400 || m.Limit == nil || math.Abs(*m.Limit-357_600) > 1e-3 {
		t.Errorf("the line is %+v, want the 338,400 sent, not the 360,000 offered, against 357,600", m)
	}
	for _, want := range []string{"required 100 requests/s", "planned 100 requests/s", "360000.0 in the window", "offered 360000", "sent 338400"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
}

func TestAPlannedRateUnderTheRequiredRateFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		factor float64
		failed []string
	}{
		{"a millionth more", 1 + 1e-6, []string{smallLine}},
		{"a difference of float arithmetic", 1 + 1e-12, nil},
	} {
		in := tenfoldLoad()
		in.Plan.Doc.Routes[1].InHour.Agents *= c.factor
		if failed := failedLoadLines(in); !slices.Equal(failed, c.failed) {
			t.Errorf("a required rate %s than the planned one: the failed load lines are %v, want %v", c.name, failed, c.failed)
		}
	}
	average := tenfoldLoad()
	average.Plan.Doc.Routes[2].Basis = "average"
	ms := runJudgeMeasures(average)
	if m := measureByID(t, ms, rareLine); !strings.Contains(m.Reason, "the mean day") {
		t.Errorf("a route planned at its mean day says %q, want the mean day named", m.Reason)
	}
	if m := measureByID(t, ms, smallLine); strings.Contains(m.Reason, "the mean day") {
		t.Errorf("a route planned from the hour says %q, want no mean day", m.Reason)
	}
	rare := &average.Plan.Doc.Routes[2]
	rare.HighestDay, rare.MeanInHour = time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC), new(rare.InHour.scaled(0.5))
	m := measureByID(t, runJudgeMeasures(average), rareLine)
	if m.State != measurePass || !strings.Contains(m.Reason, "the required rate is that of the mean day and the planned one that of its highest counted day, 2027-01-05") {
		t.Errorf("a route planned at its highest day is %s and says %q, want a pass that names both days", m.State, m.Reason)
	}
}

func TestTheFloorsFailWithoutThePlanTheRunDrove(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		failed []string
		reason string
	}{
		{"no mix file", func(in *judgeInput) { in.Plan = nil }, []string{measureLoadPlan}, "given no mix file"},
		{"no single mix file in the step", func(in *judgeInput) { in.Plan = &mixPlanFile{Unread: "the step holds 2 files"} }, []string{measureLoadPlan}, "holds 2 files"},
		{"another SHA-256", func(in *judgeInput) { in.Plan.SHA256 = "another" }, []string{measureLoadPlan}, "the run drove another file"},
		{"a capture", func(in *judgeInput) { in.Plan.Doc.Schema, in.Plan.Doc.Agents = mixSchema, nil }, []string{measureLoadPlan}, "capture of schema 1"},
		{"a change it cannot apply", func(in *judgeInput) { in.Load.MixChanges = []string{"add nothing"} }, []string{measureLoadPlan}, "add nothing"},
		{"another rate multiple", func(in *judgeInput) { in.Load.RateMultiple = 9 }, []string{measureLoadRateMultiple}, "the mix file's own multiple is 10"},
		{"a rate multiple over the file's", func(in *judgeInput) { in.Load.RateMultiple = 11 }, []string{measureLoadRateMultiple}, "rate multiple is 11"},
		{"another session multiple", func(in *judgeInput) { in.Load.SessionMultiple = 9 }, []string{measureLoadRateMultiple}, "session multiple 9"},
	} {
		in := tenfoldLoad()
		c.change(&in)
		if failed := failedLoadLines(in); !slices.Equal(failed, c.failed) {
			t.Errorf("%s: the failed load lines are %v, want %v", c.name, failed, c.failed)
			continue
		}
		if m := measureByID(t, runJudgeMeasures(in), c.failed[0]); !strings.Contains(m.Reason, c.reason) {
			t.Errorf("%s: %s says %q, want %q", c.name, m.ID, m.Reason, c.reason)
		}
	}
	capture := tenfoldLoad()
	capture.Floors, capture.Plan.Doc.Schema, capture.Plan.Doc.Agents = "", mixSchema, nil
	for _, m := range runJudgeMeasures(capture) {
		if m.ID == measureLoadPlan || m.ID == measureLoadRateMultiple || strings.HasPrefix(m.ID, "load.route.") {
			t.Errorf("a capture judged without the floors has the line %+v, want no plan", m)
		}
	}
}

func TestAPlannedRouteTheRunNeverSentFails(t *testing.T) {
	t.Parallel()
	leftOut := func(names ...string) func(*judgeInput) {
		return func(in *judgeInput) {
			for _, name := range names {
				in.Load.LeftOut = append(in.Load.LeftOut, mixLeftOut{Name: name, Why: "no form is written for it"})
			}
		}
	}
	for _, c := range []struct {
		name, route, line string
		change            func(*judgeInput)
		want              measureState
		gated             bool
		reason            string
	}{
		{"no entry", smallRoute, smallLine, func(*judgeInput) {}, measureFail, true, "never sent"},
		{"a rare route with no entry", rareRoute, rareLine, func(*judgeInput) {}, measureFail, true, "never sent"},
		{"a rare route with another left out", rareRoute, rareLine, leftOut("GET " + smallRoute), measureFail, true, "never sent"},
		{"a rare route left out, 12 a day", rareRoute, rareLine, leftOut("GET " + rareRoute + "?view=all"), measureUnmeasured, false, "no form is written for it"},
		{"a route left out at 100 a day", rareRoute, rareLine, func(in *judgeInput) {
			leftOut("GET " + rareRoute)(in)
			in.Plan.Doc.Routes[2].RequestsPerDay = 100
		}, measureUnmeasured, false, "no verdict"},
		{"a route left out at 101 a day in two rows", rareRoute, rareLine, func(in *judgeInput) {
			leftOut("GET " + rareRoute)(in)
			in.Plan.Doc.Routes[2].RequestsPerDay = 99
			in.Plan.Doc.Routes = append(in.Plan.Doc.Routes, plannedMixRoute(rareRoute, 2.0/24))
		}, measureFail, true, "over 100"},
		{"an added route left out", addedRoute, addedLine, func(in *judgeInput) {
			leftOut("GET " + addedRoute)(in)
			in.Load.MixChanges = []string{addedByHalf}
		}, measureFail, true, "a mix change of the run added it"},
	} {
		in := withoutEntry(tenfoldLoad(), c.route)
		c.change(&in)
		m := measureByID(t, runJudgeMeasures(in), c.line)
		if m.State != c.want || m.Gated != c.gated || m.Value != nil || !strings.Contains(m.Reason, c.reason) {
			t.Errorf("%s: the line is %+v, want %s (gated %t) saying %q", c.name, m, c.want, c.gated, c.reason)
		}
	}
}

func TestAnAddedRouteIsHeldToWhatTheChangeAdds(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	in.Load.MixChanges = []string{addedByHalf}
	in.Entries = append(in.Entries, replayEntryCounts{Entry: "GET " + addedRoute, Method: "GET", Route: addedRoute, Offered: 180_000, Sent: 180_000})
	if failed := failedLoadLines(in); len(failed) != 0 {
		t.Errorf("with the added 180,000 sent the failed load lines are %v, want none", failed)
	}
	short := withSent(in, addedRoute, 178_000)
	if failed := failedLoadLines(short); !slices.Equal(failed, []string{addedLine}) {
		t.Errorf("with 178,000 of the added 180,000 sent, under 180,000 - 4 x 424.3, the failed load lines are %v, want %s alone", failed, addedLine)
	}
	ms := runJudgeMeasures(in)
	if m := measureByID(t, ms, addedLine); !strings.Contains(m.Reason, "a mix change of the run added requests to it") {
		t.Errorf("the added route's line says %q, want the change named as its source", m.Reason)
	}
	if m := measureByID(t, ms, busyLine); strings.Contains(m.Reason, "added requests") {
		t.Errorf("a route no change adds to says %q", m.Reason)
	}
	if m := measureByID(t, ms, measureLoadPlan); !strings.Contains(m.Reason, addedByHalf) {
		t.Errorf("the plan says %q, want the run's change %q beside it", m.Reason, addedByHalf)
	}
}

func TestEachFailingControlOfTheCheckFailsItsOwnLine(t *testing.T) {
	t.Parallel()
	sockets := func(route string, mean float64) func(*judgeInput) {
		return func(in *judgeInput) { in.Load.SocketsMean[route] = mean }
	}
	step := func(by string, change func(*judgeInput)) func(*judgeInput) {
		return func(in *judgeInput) {
			chooseStepsHour(in.Plan.Doc.Agents, by)
			in.Load.WindowSeconds = 1200
			for i := range in.Entries {
				in.Entries[i].Offered, in.Entries[i].Sent = in.Entries[i].Offered/3, in.Entries[i].Sent/3
			}
			change(in)
		}
	}
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		failed []string
	}{
		{"20 minutes of the hour of the most writes, under another's database time", step(mixChosenByWrites, func(*judgeInput) {}), nil},
		{"20 minutes of the hour of the most searches", step(mixChosenBySearches, func(*judgeInput) {}), nil},
		{"20 minutes with the search sent at half", step(mixChosenByWrites, func(in *judgeInput) { *in = withSent(*in, searchRoute, 600) }), []string{searchLine}},
		{"20 minutes at another rate multiple", step(mixChosenByWrites, func(in *judgeInput) { in.Load.RateMultiple = 5 }), []string{measureLoadRateMultiple}},
		{"another counted hour with more writes", step(mixChosenByWrites, func(in *judgeInput) { in.Plan.Doc.Agents.Hours[1].WritesPerAgent = 4.5 }), []string{measureLoadPeakHour}},
		{"another counted hour with more searches", step(mixChosenBySearches, func(in *judgeInput) { in.Plan.Doc.Agents.Hours[1].SearchesPerAgent = 6.5 }), []string{measureLoadPeakHour}},
		{"a table with no writes", step(mixChosenByWrites, func(in *judgeInput) {
			in.Plan.Doc.Agents.Hours[0].WritesPerAgent, in.Plan.Doc.Agents.Hours[1].WritesPerAgent = 0, 0
		}), []string{measureLoadPeakHour}},
		{"the search planned and sent at half of its required rate", func(in *judgeInput) {
			i := slices.IndexFunc(in.Plan.Doc.Routes, func(r mixRoute) bool { return r.Route == searchRoute })
			in.Plan.Doc.Routes[i].RequestsPerHour[winStart.UTC().Hour()] = 180
			*in = withSent(*in, searchRoute, 1800)
		}, []string{searchLine}},
		{"the search sent at half of its planned count", func(in *judgeInput) { *in = withSent(*in, searchRoute, 1800) }, []string{searchLine}},
		{"half of the live sockets", sockets(accesslog.LiveSocketRoute, 25), []string{liveLine}},
		{"half of the document sockets", sockets(mixDocSocketRoute, 100), []string{docLine}},
		{"5% under the document sockets", sockets(mixDocSocketRoute, 190), nil},
		{"more than 5% under them", sockets(mixDocSocketRoute, 189), []string{docLine}},
		{"5% over them", sockets(mixDocSocketRoute, 210), nil},
		{"more than 5% over them", sockets(mixDocSocketRoute, 211), []string{docLine}},
		{"a socket route that the file leaves out", func(in *judgeInput) { in.Plan.Doc.Agents.Sockets = in.Plan.Doc.Agents.Sockets[:1] }, []string{docLine}},
		{"another counted hour with more database time", func(in *judgeInput) { in.Plan.Doc.Agents.Hours[1].DBMsPerAgent = 121 }, []string{measureLoadPeakHour}},
		{"another counted hour with as much", func(in *judgeInput) { in.Plan.Doc.Agents.Hours[1].DBMsPerAgent = 120 }, nil},
		{"a peak hour that does not count", func(in *judgeInput) { in.Plan.Doc.Agents.Hours[0].Counted = false }, []string{measureLoadPeakHour}},
		{"a peak hour that the table lacks", func(in *judgeInput) { in.Plan.Doc.Agents.Hours = in.Plan.Doc.Agents.Hours[1:] }, []string{measureLoadPeakHour}},
	} {
		in := tenfoldLoad()
		c.change(&in)
		if failed := failedLoadLines(in); !slices.Equal(failed, c.failed) {
			t.Errorf("%s: the failed load lines are %v, want %v", c.name, failed, c.failed)
		}
	}
	for by, want := range map[string]struct {
		unit         string
		value, limit float64
	}{mixChosenByDBTime: {unitDatabaseMs, 120, 100}, mixChosenByWrites: {"writes", 4, 3}, mixChosenBySearches: {"searches", 6, 5}} {
		in := tenfoldLoad()
		if by != mixChosenByDBTime {
			chooseStepsHour(in.Plan.Doc.Agents, by)
		}
		m := measureByID(t, runJudgeMeasures(in), measureLoadPeakHour)
		if m.Unit != want.unit || m.Value == nil || *m.Value != want.value || m.Limit == nil || *m.Limit != want.limit {
			t.Errorf("the line of an hour chosen by %s is %+v, want %g against %g in %s", by, m, want.value, want.limit, want.unit)
		}
	}
}

func TestProductionsOwnHourFailsTheAgentsRoutesAndTheSessions(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	in.Plan.Doc.Agents.Multiple, in.Load.RateMultiple, in.Load.SessionMultiple = 1, 1, 1
	in.Load.SessionsHeld, in.Load.SessionsScheduled = new(int64(2289)), 2289
	for i := range in.Entries {
		in.Entries[i].Offered, in.Entries[i].Sent = in.Entries[i].Offered/10, in.Entries[i].Sent/10
	}
	failed := failedLoadLines(in)
	for _, id := range []string{busyLine, smallLine, searchLine, measureLoadLiveSessions} {
		if !slices.Contains(failed, id) {
			t.Errorf("production's own hour at multiple 1 fails %v, want %s among them", failed, id)
		}
	}
}

func TestTheSocketLinesStandApartFromTheRequestRoutes(t *testing.T) {
	t.Parallel()
	planDocOpens := func(in *judgeInput) {
		in.Load.MixChanges = []string{"add GET " + mixDocSocketRoute + " like GET " + busyRoute + " share=0.01"}
	}
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		opens  []string
	}{
		{"the live socket alone in the plan", func(*judgeInput) {}, []string{opensLine}},
		{"both in the plan", func(in *judgeInput) {
			planDocOpens(in)
			in.Entries = append(in.Entries, replayEntryCounts{Entry: "GET " + mixDocSocketRoute, Method: "GET", Route: mixDocSocketRoute, Offered: 3600, Sent: 36})
		}, []string{opensLine, docOpensLine}},
		{"both in the plan and no entry of the document socket", planDocOpens, []string{opensLine, docOpensLine}},
		{"neither in the plan", func(in *judgeInput) {
			in.Plan.Doc.Routes = slices.DeleteFunc(in.Plan.Doc.Routes, func(r mixRoute) bool { return r.Route == accesslog.LiveSocketRoute })
		}, nil},
	} {
		in := withSent(tenfoldLoad(), accesslog.LiveSocketRoute, 10)
		c.change(&in)
		if failed := failedLoadLines(in); len(failed) != 0 {
			t.Errorf("%s: with every socket open and few opens the failed load lines are %v, want none", c.name, failed)
		}
		ms := runJudgeMeasures(in)
		at := func(id string) int { return slices.IndexFunc(ms, func(m measure) bool { return m.ID == id }) }
		last := slices.Max([]int{at(busyLine), at(smallLine), at(rareLine), at(searchLine)})
		for _, id := range append([]string{liveLine, docLine}, c.opens...) {
			if at(id) < last {
				t.Errorf("%s: %s is line %d, before the last request route's at %d", c.name, id, at(id), last)
			}
		}
		for _, id := range []string{opensLine, docOpensLine} {
			if !slices.Contains(c.opens, id) {
				if hasMeasure(ms, id) {
					t.Errorf("%s: the report has %s, which nothing plans", c.name, id)
				}
				continue
			}
			if m := measureByID(t, ms, id); m.Gated || m.State != measureFail {
				t.Errorf("%s: few of the planned opens is %+v, want a fail that is reported and gates nothing", c.name, m)
			}
		}
	}
}

func TestTheJudgeReadsThePlanFromTheMixFile(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	doc := agentsMix(10)
	doc.Routes = doc.Routes[:1]
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	inStep, elsewhere, edited := filepath.Join(dir, "mix-2026-11-30.json"), filepath.Join(t.TempDir(), "plan.json"), filepath.Join(t.TempDir(), "edited.json")
	for path, content := range map[string][]byte{inStep: b, elsewhere: b, edited: append(slices.Clone(b), '\n')} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := readMixFile(inStep); err != nil {
		t.Fatalf("the replay refuses the plan that this file's tests judge: %v", err)
	}
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: sha256Hex(b), CorpusMultiple: 10, RateMultiple: 10, SessionMultiple: 10,
		LiveSockets: mixSocketCounts{MeanOpen: 50}, DocSockets: mixSocketCounts{MeanOpen: 200},
		Entries: []mixEntryRecord{{Name: "GET " + busyRoute, Method: "GET", Route: busyRoute, Family: familyIssueRead, Kind: kindRead, PerSecond: 100,
			RequestsPerDay: 864_000, Offered: 180_000, Sent: 170_000, Answered: 170_000}}}})
	readAssembledInput(t, dir)
	judge := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(append([]string{"judge", "-step", dir, "-floors", floorsTenfold}, args...), &stdout, &stderr)
		return code, stderr.String()
	}
	lines := func() []measure {
		b, err := os.ReadFile(filepath.Join(dir, reportFile))
		if err != nil {
			t.Fatal(err)
		}
		var rep judgedStep
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatal(err)
		}
		return rep.Measures
	}
	for name, args := range map[string][]string{"the step's own": nil, "a named file": {"-mix", elsewhere}} {
		code, said := judge(args...)
		if code != exitFailed {
			t.Fatalf("%s: the judge exits %d, want 1: %s", name, code, said)
		}
		ms := lines()
		if m := measureByID(t, ms, measureLoadPlan); m.State != measurePass || !strings.Contains(m.Reason, sha256Hex(b)) {
			t.Errorf("%s: the plan is %+v, want a pass naming the file's SHA-256", name, m)
		}
		if m := measureByID(t, ms, busyLine); m.State != measureFail || *m.Value != 170_000 || math.Abs(*m.Limit-(180_000-4*math.Sqrt(180_000))) > 1e-3 {
			t.Errorf("%s: the route's line is %+v, want 170,000 failed against 180,000 - 4 x 424.3", name, m)
		}
		for id, open := range map[string]float64{liveLine: 50, docLine: 200} {
			if m := measureByID(t, ms, id); m.State != measurePass || *m.Value != open {
				t.Errorf("%s: %s is %+v, want a pass at the run's mean of %g open", name, id, m, open)
			}
		}
	}
	md, err := os.ReadFile(filepath.Join(dir, reportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| 2026-12-01 | yes | 2289.0 |", "| 2026-12-02 | no |", "down for 11 minutes", "| 2026-12-01T12:00:00Z | yes | 120.0 |",
		"| 2026-12-01T14:00:00Z | no | 200.0 |", "down for 4 minutes", "| agents | 36560 | 101.5 | 100.0% |", "version 4", "version 7",
		"5xx to 0.05% of the 2000 requests of GET /api/v1/search and GET /api/v1/search/results in the peak hour, and to 0.15% of 62000 on the mean day",
		"Left out on purpose, by the measurement page: the requests that production names `unmatched`", "had 720, 0.2 a second; at this load they would be 2 a second"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("REPORT.md does not hold %q of the mix file's own record", want)
		}
	}
	if code, _ := judge("-mix", edited); code != exitFailed {
		t.Errorf("with a file of another SHA-256 the judge exits %d, want 1", code)
	}
	if m := measureByID(t, lines(), measureLoadPlan); m.State != measureFail || !strings.Contains(m.Reason, "the run drove another file") {
		t.Errorf("with a file of another SHA-256 the plan is %+v, want a fail", m)
	}
	if code, said := judge("-mix", filepath.Join(dir, "absent.json")); code != exitJudgeInputError || !strings.Contains(said, "absent.json") {
		t.Errorf("with a file that is not there the judge exits %d saying %q, want %d naming it", code, said, exitJudgeInputError)
	}

	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: sha256Hex(b), CorpusMultiple: 10, RateMultiple: 10, Share: 0.5, SessionMultiple: 10,
		Entries: []mixEntryRecord{{Name: "GET " + busyRoute, Method: "GET", Route: busyRoute, Family: familyIssueRead, Kind: kindRead, PerSecond: 50,
			RequestsPerDay: 864_000, Offered: 90_000, Sent: 89_000, Answered: 89_000}}}})
	readAssembledInput(t, dir)
	judge()
	if m := measureByID(t, lines(), busyLine); m.State != measurePass || *m.Value != 89_000 || math.Abs(*m.Limit-(90_000-4*300)) > 1e-3 {
		t.Errorf("at a share of 0.5 the route's line is %+v, want 89,000 passed against 90,000 - 4 x 300", m)
	}
	if md, err = os.ReadFile(filepath.Join(dir, reportMarkdownFile)); err != nil || !strings.Contains(string(md), "**The run sent a share of 0.5 of the load: this decides nothing about the run at ten times.**") {
		t.Errorf("REPORT.md of a run at a share of 0.5 (%v) does not say above its lines that it decides nothing about the run at ten times", err)
	}
	if strings.Contains(string(md), "after the judged hour") || !strings.Contains(string(md), "## The planned load, in the hour chosen by database time") {
		t.Error("REPORT.md of the judged hour does not say that database time chose it, or calls it a step after the judged hour")
	}

	chooseStepsHour(doc.Agents, mixChosenByWrites)
	if b, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inStep, b, 0o600); err != nil {
		t.Fatal(err)
	}
	writeJudgeStepJSON(t, dir, backgroundStartFile, backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, At: winStart})
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: sha256Hex(b), CorpusMultiple: 10, RateMultiple: 10, SessionMultiple: 10,
		Entries: []mixEntryRecord{{Name: "GET " + busyRoute, Method: "GET", Route: busyRoute, Family: familyIssueRead, Kind: kindRead, PerSecond: 100,
			RequestsPerDay: 864_000, Offered: 180_000, Sent: 180_000, Answered: 180_000}}}})
	judged := winStart.Add(-3 * 24 * time.Hour).Truncate(24 * time.Hour)
	if day := readAssembledInput(t, dir).MixDay; day == nil || !day.From.Equal(judged) || !day.To.Equal(judged.Add(24*time.Hour)) {
		t.Errorf("the stand-ins of a step after the judged hour are held to the day %+v, want the judged hour's, from %s", day, judged)
	}
	judge()
	const said = "the hour from 2026-12-01T12:00:00Z, chosen by writes, in a step after the judged hour from 2026-11-28T13:00:00Z: its lines have the same limits and change nothing of the judged hour's result"
	if m := measureByID(t, lines(), measureLoadPlan); m.State != measurePass || !strings.HasPrefix(m.Reason, said) {
		t.Errorf("the plan of a step after the judged hour is %+v, want a pass that begins %q", m, said)
	}
	if md, err = os.ReadFile(filepath.Join(dir, reportMarkdownFile)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"**The run sent " + said + ".**", "## The planned load of a step after the judged hour, in the hour chosen by writes",
		"a schedule of its minutes is not part of this step", "It is not part of this step: the phase before the window", "in the hour of the most writes, and to 0.15%",
		"| 2026-12-01T12:00:00Z | yes | 120.0 | 4 | 6 |"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("REPORT.md of a step after the judged hour does not hold %q", want)
		}
	}
	if strings.Contains(string(md), "Unmeasured: the step holds no "+prewindowFile) {
		t.Error("REPORT.md of a step after the judged hour calls the phase before the window unmeasured")
	}
}

// TestARunAtAShareOfTheLoadPassesNoLoad: at a share of 0.5 each route is held to half of its planned
// count, and its line keeps its value and its limit. The load as a whole has no verdict, with the
// floors and without them. The same requests in a run that names no share fail their lines, and so
// does a step whose webhooks were sent at another share than its requests.
func TestARunAtAShareOfTheLoadPassesNoLoad(t *testing.T) {
	t.Parallel()
	halved := func(share float64) judgeInput {
		in := tenfoldLoad()
		in.Load.Share = share
		for i := range in.Entries {
			in.Entries[i].Offered, in.Entries[i].Sent = in.Entries[i].Offered/2, in.Entries[i].Sent/2
		}
		return in
	}
	loadExit := func(in judgeInput) ([]measure, int, []string) {
		ms := slices.DeleteFunc(runJudgeMeasures(in), func(m measure) bool { return !strings.HasPrefix(m.ID, "load.") })
		code, named := reportExit(ms)
		return ms, code, named
	}
	if _, code, named := loadExit(tenfoldLoad()); code != exitAllPass {
		t.Fatalf("the whole load exits %d naming %v, want a pass", code, named)
	}
	for _, floors := range []string{floorsTenfold, ""} {
		in := halved(0.5)
		in.Floors = floors
		ms, code, named := loadExit(in)
		if code != exitUnmeasured || !slices.Equal(named, []string{measureLoadShare}) {
			t.Errorf("a share of 0.5 under the floors %q exits %d naming %v, want no verdict for %s alone", floors, code, named, measureLoadShare)
		}
		if m := measureByID(t, ms, measureLoadShare); m.Value == nil || *m.Value != 0.5 || !strings.Contains(m.Reason, "a share of 0.5 of the load: this decides nothing about the run at ten times") {
			t.Errorf("the share's line is %+v, want 0.5, which decides nothing", m)
		}
		if m := measureByID(t, ms, busyLine); m.State != measurePass || *m.Value != 180_000 || math.Abs(*m.Limit-(180_000-4*math.Sqrt(180_000))) > 1e-3 {
			t.Errorf("at a share of 0.5 the route's line is %+v, want 180,000 passed against 180,000 - 4 x 424.3", m)
		}
	}
	for _, share := range []float64{0, 1} {
		if failed := failedLoadLines(halved(share)); !slices.Contains(failed, busyLine) || !slices.Contains(failed, searchLine) {
			t.Errorf("half of the plan sent by a run that names the share %g fails %v, want its routes' lines", share, failed)
		}
	}
	for _, c := range []struct {
		requests, webhooks float64
		failed             []string
	}{{0.5, 0.5, nil}, {0.5, 1, []string{measureLoadShare}}, {0.5, 0, []string{measureLoadShare}}} {
		in := halved(c.requests)
		in.Background.Webhooks = &webhooksSummary{Share: c.webhooks}
		if failed := failedLoadLines(in); !slices.Equal(failed, c.failed) {
			t.Errorf("requests at the share %g and webhooks at %g fail %v, want %v", c.requests, c.webhooks, failed, c.failed)
		}
	}
}

// TestARunWithOneProjectLinesPassesNoLoad: a run that sends extra requests to one project has no
// verdict on the load as a whole, with the floors and without them, while each other load line keeps
// its value, limit and state.
func TestARunWithOneProjectLinesPassesNoLoad(t *testing.T) {
	t.Parallel()
	for _, floors := range []string{floorsTenfold, ""} {
		loadOf := func(project string) []measure {
			in := tenfoldLoad()
			in.Floors, in.Load.OneProject = floors, project
			return slices.DeleteFunc(runJudgeMeasures(in), func(m measure) bool { return !strings.HasPrefix(m.ID, "load.") })
		}
		ms := loadOf("ED")
		if code, named := reportExit(ms); code != exitUnmeasured || !slices.Equal(named, []string{measureLoadOneProject}) {
			t.Errorf("a run with one-project lines under the floors %q exits %d naming %v, want no verdict for %s alone", floors, code, named, measureLoadOneProject)
		}
		if m := measureByID(t, ms, measureLoadOneProject); m.State != measureUnmeasured || !strings.Contains(m.Reason, "ED") {
			t.Errorf("the line of the project is %+v, want it unmeasured, naming ED", m)
		}
		plain := loadOf("")
		if code, named := reportExit(plain); code != exitAllPass || len(plain) != len(ms)-1 {
			t.Errorf("the same run without the lines exits %d naming %v on %d lines, want a pass on %d", code, named, len(plain), len(ms)-1)
		}
		for _, m := range plain {
			if got := measureByID(t, ms, m.ID); got.State != m.State || shown(got.Value) != shown(m.Value) || shown(got.Limit) != shown(m.Limit) {
				t.Errorf("%s is %+v with the one-project lines, want %+v", m.ID, got, m)
			}
		}
	}
}

// TestAOneProjectLineCountsInItsRoutesPlannedRate: the judge plans a route at its own requests and
// those of a one-project line together: a number an hour at the run's share, with no rate multiple.
func TestAOneProjectLineCountsInItsRoutesPlannedRate(t *testing.T) {
	t.Parallel()
	doc := agentsMix(10)
	create := plannedMixRoute("/api/v1/issues", 360)
	class := classifyRoute("POST", create.Route)
	create.Method, create.Family, create.Kind = "POST", class.Family, class.Kind
	doc.Routes = append(doc.Routes, create)
	planned := func(changes ...string) mixPlannedRoute {
		routes, err := doc.plannedRoutes(changes, 0.5)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(routes, func(r mixPlannedRoute) bool { return r.Method == "POST" && r.Route == create.Route })
		if i < 0 {
			t.Fatalf("the plan holds no %s %s: %+v", create.Method, create.Route, routes)
		}
		return routes[i]
	}
	own, both := planned(), planned("add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570")
	if extra := both.PerSecond - own.PerSecond; own.PerSecond <= 0 || math.Abs(extra-2570.0/3600*0.5) > 1e-9 || !both.Added || own.Added {
		t.Errorf("the route is planned at %+v and with the line at %+v, want %g/s more", own, both, 2570.0/3600*0.5)
	}
}

func TestARouteAMixChangeAddsToHasItsLinesWhateverItsCount(t *testing.T) {
	t.Parallel()
	const quiet, other, over = "/api/v1/issues/{key}/references", "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}"
	perDay := func(route string, day float64) mixRoute {
		r := plannedMixRoute(route, day/24)
		r.RequestsPerDay = day
		return r
	}
	doc := agentsMix(10)
	doc.Routes = []mixRoute{perDay(quiet, 500), perDay(other, 500), perDay(over, 1001)}
	judged := func(t *testing.T, changes []mixChange) map[string]bool {
		t.Helper()
		dir := judgeInputFixture(t)
		writeJudgeStepJSON(t, dir, "mix-2026-11-30.json", doc)
		rec := &mixRecord{RateMultiple: 10, SessionMultiple: 10, Changes: changes}
		for _, r := range doc.Routes {
			rec.Entries = append(rec.Entries, mixEntryRecord{Name: "GET " + r.Route, Method: "GET", Route: r.Route, Family: r.Family, Kind: r.Kind,
				PerSecond: 1, RequestsPerDay: r.RequestsPerDay + 4000, Offered: 1800, Sent: 1800, Answered: 1800})
		}
		writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: rec})
		readAssembledInput(t, dir)
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		has := map[string]bool{}
		ms := runJudgeMeasures(in)
		for _, r := range doc.Routes {
			lines := 0
			for _, stat := range []string{"p95", "p99", "5xx_rate"} {
				if hasMeasure(ms, "route.GET "+r.Route+"."+stat) {
					lines++
				}
			}
			if lines != 0 && lines != 3 {
				t.Errorf("GET %s has %d of its p95, p99 and 5xx lines", r.Route, lines)
			}
			has[r.Route] = lines == 3
		}
		return has
	}
	for _, c := range []struct {
		name    string
		changes []mixChange
		quiet   bool
	}{
		{"no change", nil, false},
		{"an add", []mixChange{{Op: "add", Source: "GET " + over, Target: "GET " + quiet + "?view=all", Share: 0.1}}, true},
		{"a move", []mixChange{{Op: "move", Source: "GET " + over, Target: "GET " + quiet, Share: 0.1}}, true},
		{"a redraw", []mixChange{{Op: mixRedrawOp, Target: "GET " + quiet, MaxBytes: 1000}}, false},
	} {
		has := judged(t, c.changes)
		if has[quiet] != c.quiet || has[other] || !has[over] {
			t.Errorf("%s: the routes with lines of their own are %v, want the 1,001 a day always, the changed 500 a day %t and the other 500 a day never", c.name, has, c.quiet)
		}
	}
}
