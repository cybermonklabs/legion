package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	callsUploadRoute = "/api/v1/issues/{key}/artifacts"
	callsCreateRoute = "/api/v1/issues"
	callsUpload      = "POST " + callsUploadRoute
	callsComment     = "POST " + smallRoute
	callsCreate      = "POST " + callsCreateRoute
	callsRead        = "GET " + busyRoute
)

func callLine(at time.Time, name, agent string, status int, numbers string) string {
	method, route, _ := strings.Cut(name, " ")
	return fmt.Sprintf("time=%s level=INFO msg=\"dispatch: request\" method=%s route=%s user_agent=%q status=%d elapsed_ms=5 %s\n",
		at.UTC().Format(time.RFC3339Nano), method, route, agent, status, numbers)
}

func callsOf(dbP50, dbP95, bytesP50, bytesP95 int64) *mixRouteCalls {
	return &mixRouteCalls{Succeeded: 1000, DBCalls: &mixSpread{Lines: 1000, P50: dbP50, P95: &dbP95}, AnswerBytes: &mixSpread{Lines: 1000, P50: bytesP50, P95: &bytesP95}}
}

func callsMixRoute(name string, perHour float64, calls *mixRouteCalls) mixRoute {
	method, route, _ := strings.Cut(name, " ")
	r := plannedMixRoute(route, perHour)
	r.Method, r.Kind, r.Calls = method, classifyRoute(method, route).Kind, calls
	return r
}

func withCalls(in judgeInput, name string, production, run *mixRouteCalls) judgeInput {
	method, route, _ := strings.Cut(name, " ")
	for i := range in.Plan.Doc.Routes {
		if r := &in.Plan.Doc.Routes[i]; r.Method == method && r.Route == route {
			r.Calls = production
		}
	}
	in.RouteCalls = slices.DeleteFunc(slices.Clone(in.RouteCalls), func(c runRouteCalls) bool { return c.Method == method && c.Route == route })
	if run != nil {
		in.RouteCalls = append(in.RouteCalls, runRouteCalls{Method: method, Route: route, Requests: run.Succeeded, mixRouteCalls: *run})
	}
	return in
}

func withEvenCalls(in judgeInput) judgeInput {
	for _, r := range in.Plan.Doc.Routes {
		in = withCalls(in, mixEntryName(r.Method, r.Route, ""), callsOf(100, 200, 1000, 2000), callsOf(100, 200, 1000, 2000))
	}
	return in
}

func callsLoad() judgeInput {
	in := tenfoldLoad()
	for name, perHour := range map[string]float64{callsComment: 2960, callsCreate: 1000, callsUpload: 40} {
		method, route, _ := strings.Cut(name, " ")
		in.Plan.Doc.Routes = append(in.Plan.Doc.Routes, callsMixRoute(name, perHour, nil))
		in.Entries = append(in.Entries, replayEntryCounts{Entry: name, Method: method, Route: route, Offered: int64(10 * perHour), Sent: int64(10 * perHour)})
	}
	return withEvenCalls(in)
}

func lighterNamed(in judgeInput) []string {
	named := []string{}
	for _, l := range in.comparedRoutes().Lighter {
		named = append(named, l.String())
	}
	return named
}

func routeCallsMarkdown(in judgeInput) string {
	var b strings.Builder
	renderRouteCallsMarkdown(&b, in.comparedRoutes())
	return b.String()
}

func TestARouteUnderFourFifthsOfProductionIsNamed(t *testing.T) {
	t.Parallel()
	const named = "lighter than production: " + callsComment + ", "
	for _, c := range []struct {
		name string
		run  *mixRouteCalls
		want []string
	}{
		{"as heavy", callsOf(100, 200, 1000, 2000), nil},
		{"heavier", callsOf(300, 600, 3000, 6000), nil},
		{"at 80% in each number", callsOf(80, 160, 800, 1600), nil},
		{"the median of db_calls under it", callsOf(79, 160, 800, 1600), []string{named + "median db_calls, 0.790"}},
		{"the p95 of db_calls under it", callsOf(80, 159, 800, 1600), []string{named + "p95 db_calls, 0.795"}},
		{"the median of the answer's bytes under it", callsOf(80, 160, 799, 1600), []string{named + "median answer bytes, 0.799"}},
		{"the p95 of the answer's bytes under it", callsOf(80, 160, 800, 1590), []string{named + "p95 answer bytes, 0.795"}},
		{"none at all", callsOf(0, 0, 0, 0), []string{named + "median db_calls, 0.000", named + "p95 db_calls, 0.000", named + "median answer bytes, 0.000", named + "p95 answer bytes, 0.000"}},
	} {
		in := withCalls(callsLoad(), callsComment, callsOf(100, 200, 1000, 2000), c.run)
		if got := lighterNamed(in); !slices.Equal(got, c.want) {
			t.Errorf("%s: the report names %q, want %q", c.name, got, c.want)
		}
	}
	empty := withCalls(callsLoad(), callsComment, callsOf(100, 200, 0, 2000), callsOf(100, 200, 0, 2000))
	if got, md := lighterNamed(empty), routeCallsMarkdown(empty); len(got) != 0 || !strings.Contains(md, " | 0 / 0 / — | ") {
		t.Errorf("a route whose median answer is empty in production too is named %q, want no ratio of it:\n%s", got, md)
	}
	if md := routeCallsMarkdown(callsLoad()); !strings.Contains(md, "None of the 16 ratios of the table is under 0.8.") {
		t.Errorf("with no lighter route the section does not say how many ratios it read:\n%s", md)
	}
}

func TestTheTableHoldsEachRouteOfOnePercentOfItsKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(routeOf func(name string) *mixRoute)
		want   []string
	}{
		{"40 uploads of 4,000 writes, and 360 searches of 36,460 reads", func(func(string) *mixRoute) {}, []string{callsComment, callsCreate, callsUpload, callsRead}},
		{"39 uploads of 3,999 writes", func(routeOf func(string) *mixRoute) { routeOf(callsUpload).InHour.Agents = 39 }, []string{callsComment, callsCreate, callsRead}},
		{"370 searches of 36,470 reads", func(routeOf func(string) *mixRoute) { routeOf("GET " + searchRoute).InHour.Browsers = 10 },
			[]string{callsComment, callsCreate, callsUpload, callsRead, "GET " + searchRoute}},
		{"creates at their mean day's rate, with none in the hour", func(routeOf func(string) *mixRoute) { routeOf(callsCreate).Basis = mixBasisAverage },
			[]string{callsComment, callsUpload, callsRead}},
		{"many opens of the live socket", func(routeOf func(string) *mixRoute) { routeOf("GET " + accesslog.LiveSocketRoute).InHour.Agents = 3000 },
			[]string{callsComment, callsCreate, callsUpload, callsRead}},
	} {
		in := callsLoad()
		c.change(func(name string) *mixRoute {
			i := slices.IndexFunc(in.Plan.Doc.Routes, func(r mixRoute) bool { return mixEntryName(r.Method, r.Route, "") == name })
			return &in.Plan.Doc.Routes[i]
		})
		var got []string
		for _, r := range in.comparedRoutes().Routes {
			got = append(got, r.Route)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the table holds %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheTableSaysWhyANumberIsMissing(t *testing.T) {
	t.Parallel()
	few := callsOf(100, 200, 1000, 2000)
	few.DBCalls.Lines, few.DBCalls.P95 = 12, nil
	unlogged := callsOf(100, 200, 1000, 2000)
	unlogged.DBCalls = nil
	whole := callsOf(100, 200, 1000, 2000)
	const median = "not compared with production: " + callsComment + ", median "
	const sizes = " | 1000 / 1000 / 1.000 | 2000 / 2000 / 1.000 | "
	for _, c := range []struct {
		name            string
		production, run *mixRouteCalls
		row             string
		named           []string
	}{
		{"each number on both sides", whole, whole, " | 1000 | 1000 | 100 / 100 / 1.000 | 200 / 200 / 1.000" + sizes, nil},
		{"no db_calls in the run's lines", whole, unlogged, " | 1000 | 1000 | 100 / not logged / — | 200 / not logged / —" + sizes + "not yet explained", []string{median + "db_calls, not logged"}},
		{"no db_calls in production's lines", unlogged, whole, " | 1000 | 1000 | not logged / 100 / — | not logged / 200 / —" + sizes, nil},
		{"12 lines of the run", whole, few, " | 1000 | 1000 | 100 / 100 / 1.000 | 200 / too few lines for a p95 (12) / —" + sizes, nil},
		{"no request of the run", whole, nil, " | 0 | 0 | 100 / no request with success / — | 200 / no request with success / — | 1000 / no request with success / — | 2000 / no request with success / — | not yet explained",
			[]string{median + "db_calls, no request with success", median + "answer bytes, no request with success"}},
		{"no number of the route in the mix file", nil, whole, " | 1000 | 1000 | not in the mix file / 100 / — | not in the mix file / 200 / — | not in the mix file / 1000 / — | not in the mix file / 2000 / — | ", nil},
	} {
		in := withCalls(callsLoad(), callsComment, c.production, c.run)
		if md, row := routeCallsMarkdown(in), "| "+callsComment+c.row+" |\n"; !strings.Contains(md, row) {
			t.Errorf("%s: the table has no row %q:\n%s", c.name, row, md)
		}
		if got := lighterNamed(in); !slices.Equal(got, c.named) {
			t.Errorf("%s: the report names %q, want %q", c.name, got, c.named)
		}
	}
}

func TestTheReportSaysWhyItComparesNoRoute(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		want   string
	}{
		{"a mix file from before the numbers", func(in *judgeInput) {
			for i := range in.Plan.Doc.Routes {
				in.Plan.Doc.Routes[i].Calls = nil
			}
		}, "mix-agents.json holds no db_calls and no answer bytes of production's hour"},
		{"a run whose requests do not name the replay", func(in *judgeInput) { in.RouteCalls = nil }, "no request of the window with the replay's User-Agent, loadgen-replay"},
		{"another mix file than the run's", func(in *judgeInput) { in.Plan.SHA256 = "another" }, "the run drove another file"},
	} {
		in := withCalls(callsLoad(), callsComment, callsOf(100, 200, 1000, 2000), callsOf(1, 1, 1, 1))
		c.change(&in)
		md := routeCallsMarkdown(in)
		if !strings.Contains(md, c.want) || strings.Contains(md, "| route |") {
			t.Errorf("%s: the section does not say %q in place of the table:\n%s", c.name, c.want, md)
		}
		if err := in.comparedRoutes().checkExplained(explainedRoutes{callsComment: "short comments"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: an explanation with no table to stand in gives %v, want a refusal with %q", c.name, err, c.want)
		}
	}
}

func TestALighterRoutesPassCountsOnceItIsExplained(t *testing.T) {
	t.Parallel()
	load := func(run *mixRouteCalls, explained explainedRoutes) judgeInput {
		in := withCalls(callsLoad(), callsComment, callsOf(100, 200, 1000, 2000), run)
		in.RouteDaily, in.Families = map[string]int64{callsComment: 5000, callsRead: 5000}, []routeClass{{familyComments, kindWrite}}
		httpObs(in.Window.Delta, "POST", smallRoute, "2xx", slices.Repeat([]float64{0.1}, 1000)...)
		httpObs(in.Window.Delta, "GET", busyRoute, "2xx", slices.Repeat([]float64{0.1}, 1000)...)
		in.Explained = explained
		return in
	}
	line := "load.route." + callsComment
	own := []string{"route." + callsComment + ".p95", "route." + callsComment + ".p99", "route." + callsComment + ".5xx_rate", line}
	others := []string{"load.route." + callsRead, "load.route." + callsCreate, "route." + callsRead + ".p95", "family.comments.write.p95"}
	states := func(ms []measure, ids []string, want measureState) {
		t.Helper()
		for _, id := range ids {
			if m := measureByID(t, ms, id); m.State != want {
				t.Errorf("%s is %q, want %q: %+v", id, m.State, want, m)
			}
		}
	}
	heavy, light := callsOf(100, 200, 1000, 2000), callsOf(50, 200, 1000, 2000)
	exit := func(ms []measure) (int, []string) {
		return reportExit(slices.DeleteFunc(slices.Clone(ms), func(m measure) bool { return !slices.Contains(own, m.ID) && !slices.Contains(others, m.ID) }))
	}
	even := runJudgeMeasures(load(heavy, nil))
	states(even, append(slices.Clone(own), others...), measurePass)
	if code, named := exit(even); code != exitAllPass {
		t.Errorf("over a run as heavy as production the lines exit %d naming %v, want 0", code, named)
	}

	lighter := runJudgeMeasures(load(light, nil))
	states(lighter, own, "pass, not yet explained: lighter than production")
	states(lighter, others, measurePass)
	if code, named := exit(lighter); code != exitUnmeasured || !slices.Equal(named, own) {
		t.Errorf("the lines exit %d naming %v, want 2 naming the route's own lines %v", code, named, own)
	}
	if m := measureByID(t, lighter, line); !strings.HasPrefix(m.Reason, "lighter than production: median db_calls 0.500;") {
		t.Errorf("the route's line says %q, want the light number first", m.Reason)
	}
	if got := notPassedWord(lighter, line); got != "NOT YET EXPLAINED" {
		t.Errorf("the judge's log calls the route's line %q", got)
	}

	explained := runJudgeMeasures(load(light, explainedRoutes{callsComment: "the copy holds short comments"}))
	states(explained, append(slices.Clone(own), others...), measurePass)
	if m := measureByID(t, explained, line); !strings.HasPrefix(m.Reason, "lighter than production: median db_calls 0.500, explained: the copy holds short comments;") {
		t.Errorf("the explained route's line says %q, want the reason", m.Reason)
	}
	if code, named := exit(explained); code != exitAllPass {
		t.Errorf("with the reason given the lines exit %d naming %v, want 0", code, named)
	}

	short := load(light, nil)
	for i := range short.Entries {
		if short.Entries[i].Entry == callsComment {
			short.Entries[i].Sent = 1
		}
	}
	states(runJudgeMeasures(short), []string{line}, measureFail)
}

func TestARouteWithNoNumberOfTheRunIsNotYetExplained(t *testing.T) {
	t.Parallel()
	whole, unlogged, sizeless, light, few := callsOf(100, 200, 1000, 2000), callsOf(100, 200, 1000, 2000), callsOf(100, 200, 1000, 2000), callsOf(100, 200, 500, 2000), callsOf(100, 200, 1000, 2000)
	unlogged.DBCalls, sizeless.AnswerBytes, light.DBCalls = nil, nil, nil
	few.DBCalls.Lines, few.DBCalls.P95 = 12, nil
	const reason = "the copy refuses each of them"
	for _, c := range []struct {
		name            string
		production, run *mixRouteCalls
		found           string
	}{
		{"no db_calls in the run's lines", whole, unlogged, "not compared with production: median db_calls (not logged)"},
		{"no answer bytes in the run's lines", whole, sizeless, "not compared with production: median answer bytes (not logged)"},
		{"no request with success", whole, &mixRouteCalls{}, "not compared with production: median db_calls (no request with success), median answer bytes (no request with success)"},
		{"no db_calls and a lighter answer", whole, light, "lighter than production: median answer bytes 0.500; not compared with production: median db_calls (not logged)"},
		{"12 lines of the run", whole, few, ""},
		{"no db_calls on either side", unlogged, unlogged, ""},
		{"no number of the route in the mix file", nil, unlogged, ""},
	} {
		in := withCalls(callsLoad(), callsComment, c.production, c.run)
		judged := func() (own, other measure) {
			ms := runJudgeMeasures(in)
			return measureByID(t, ms, "load.route."+callsComment), measureByID(t, ms, "load.route."+callsCreate)
		}
		own, other := judged()
		if want := c.found + "; the pass counts once"; c.found != "" && (own.State != measureLighter || !own.Gated || !strings.HasPrefix(own.Reason, want)) {
			t.Errorf("%s: the route's line is %+v, want a pass not yet explained, saying %q", c.name, own, want)
		}
		if c.found == "" && (own.State != measurePass || strings.Contains(own.Reason, "with production")) {
			t.Errorf("%s: the route's line is %+v, want a pass", c.name, own)
		}
		if other.State != measurePass {
			t.Errorf("%s: another route's line is %+v, want a pass", c.name, other)
		}
		in.Explained = explainedRoutes{callsComment: reason}
		if err := in.comparedRoutes().checkExplained(in.Explained); err != nil {
			t.Errorf("%s: the reason is refused: %v", c.name, err)
		}
		own, _ = judged()
		if want := c.found + ", explained: " + reason; own.State != measurePass || (c.found != "" && !strings.HasPrefix(own.Reason, want)) {
			t.Errorf("%s: with the reason given the route's line is %+v, want a pass saying %q", c.name, own, want)
		}
	}
}

func TestTheTenfoldFloorsNeedAComparedRoute(t *testing.T) {
	t.Parallel()
	const line = "load.route_calls"
	bare := func(in *judgeInput) {
		for i := range in.Plan.Doc.Routes {
			in.Plan.Doc.Routes[i].Calls = nil
		}
	}
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		want   measureState
		reason string
	}{
		{"numbers of each route", func(*judgeInput) {}, measurePass, "4 routes compared, of the 4 in the table"},
		{"no success of one route", func(in *judgeInput) { *in = withCalls(*in, callsComment, callsOf(1, 1, 1, 1), nil) }, measurePass, "3 routes compared, of the 4 in the table"},
		{"no success of any route", func(in *judgeInput) { in.RouteCalls = []runRouteCalls{{Method: "GET", Route: busyRoute, Requests: 9}} }, measureUnmeasured, "no route of the table has a number"},
		{"a mix file from before the numbers", bare, measureUnmeasured, "mix-agents.json holds no db_calls and no answer bytes of production's hour"},
		{"no line of the replay", func(in *judgeInput) { in.RouteCalls = nil }, measureUnmeasured, "no request of the window with the replay's User-Agent, loadgen-replay"},
		{"another mix file than the run's", func(in *judgeInput) { in.Plan.SHA256 = "another" }, measureUnmeasured, "the run drove another file"},
	} {
		for _, floors := range []string{floorsTenfold, ""} {
			in := callsLoad()
			c.change(&in)
			in.Floors = floors
			if m := measureByID(t, runJudgeMeasures(in), line); m.State != c.want || m.Gated != (floors == floorsTenfold) || !strings.Contains(m.Reason, c.reason) {
				t.Errorf("%s, under the floors %q: the line is %+v, want %s saying %q", c.name, floors, m, c.want, c.reason)
			}
		}
	}

	loadExit := func(in judgeInput) (int, []string) {
		return reportExit(slices.DeleteFunc(runJudgeMeasures(in), func(m measure) bool { return !strings.HasPrefix(m.ID, "load.") }))
	}
	if code, named := loadExit(callsLoad()); code != exitAllPass {
		t.Errorf("a load with the numbers of each route exits %d naming %v, want 0", code, named)
	}
	empty := callsLoad()
	bare(&empty)
	if code, named := loadExit(empty); code != exitUnmeasured || !slices.Equal(named, []string{line}) {
		t.Errorf("the same load with no comparison exits %d naming %v, want 2 naming %s alone", code, named, line)
	}
	empty.Floors = ""
	if code, named := loadExit(empty); code != exitAllPass {
		t.Errorf("without the floors it exits %d naming %v, want 0", code, named)
	}

	for name, plan := range map[string]*mixPlanFile{"no mix file": nil, "no single mix file": {Unread: "the step holds 2 files"},
		"a capture": {Name: "mix.json", SHA256: "planned", Doc: mixDocument{Schema: mixSchema}}} {
		in := callsLoad()
		in.Plan = plan
		if hasMeasure(runJudgeMeasures(in), line) {
			t.Errorf("%s: the judge has the line %s, want none for a run with no plan by agents", name, line)
		}
	}
}

func TestJudgeInputTakesTheCallsOfTheReplaysRequestsInTheWindow(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	end := winStart.Add(30 * time.Minute)
	logs := map[string]string{
		"final-metrics-pod.log": callLine(winStart.Add(-time.Nanosecond), callsRead, "loadgen-replay", 200, "bytes=9000 db_calls=900") +
			callLine(winStart, callsRead, "loadgen-replay", 200, "bytes=100 db_calls=10") +
			callLine(winStart.Add(time.Minute), callsRead, "Go-http-client/1.1", 200, "bytes=9000 db_calls=900") +
			callLine(winStart.Add(time.Minute), callsRead, "loadgen-replay", 404, "bytes=9000 db_calls=900") +
			callLine(end, callsRead, "loadgen-replay", 200, "bytes=9000 db_calls=900"),
		"final-metrics-pod-b.log": callLine(end.Add(-time.Nanosecond), callsRead, "loadgen-replay", 200, "bytes=300 db_calls=30") +
			callLine(winStart.Add(time.Minute), callsRead, "loadgen-replay", 200, "bytes=200 db_calls=20") +
			callLine(winStart.Add(time.Minute), callsUpload, "loadgen-replay", 201, "bytes=561"),
	}
	for name, text := range logs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := json.Marshal(readAssembledInput(t, dir).RouteCalls)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"method":"GET","route":"/api/v1/issues/{key}","requests":4,"succeeded":3,"db_calls":{"lines":3,"p50":20},"answer_bytes":{"lines":3,"p50":200}},` +
		`{"method":"POST","route":"/api/v1/issues/{key}/artifacts","requests":1,"succeeded":1,"answer_bytes":{"lines":1,"p50":561}}]`
	if string(got) != want {
		t.Errorf("judge-input.json holds the calls %s, want %s", got, want)
	}
}

type judgedCalls struct {
	Measures   []measure         `json:"measures"`
	RouteCalls *reportRouteCalls `json:"route_calls"`
}

func TestARunOfSmallBinaryUploadsNamesTheUploadRouteAlone(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	numbers := map[string]func(i int) string{
		callsRead:    func(i int) string { return fmt.Sprintf("bytes=%d db_ms=9 db_calls=%d", 9000+100*i, 11+i%5) },
		callsComment: func(i int) string { return fmt.Sprintf("bytes=%d db_ms=99 db_calls=%d", 1800+10*i, 60+i) },
		callsUpload:  func(i int) string { return fmt.Sprintf("bytes=%d db_ms=99 db_calls=%d", 555+i%9, 62+2*i) },
	}
	smallBinary := func(i int) string { return fmt.Sprintf("bytes=%d db_ms=20 db_calls=%d", 555+i%9, 40+i%3) }
	production := callTallies{}
	var log strings.Builder
	for _, name := range []string{callsRead, callsComment, callsUpload} {
		for i := range 40 {
			at := winStart.Add(time.Duration(i) * time.Second)
			line, ok := parseRequestLine(at, strings.TrimSpace(callLine(at, name, agentsTestCLI, 200, numbers[name](i))))
			if !ok {
				t.Fatalf("a line of %s does not read", name)
			}
			production.add(line)
			sent := numbers[name]
			if name == callsUpload {
				sent = smallBinary
			}
			log.WriteString(callLine(at, name, "loadgen-replay", 200, sent(i)))
		}
	}
	doc := agentsMix(10)
	doc.Routes = nil
	record := mixRecord{CorpusMultiple: 10, RateMultiple: 10, SessionMultiple: 10, LiveSockets: mixSocketCounts{MeanOpen: 50}, DocSockets: mixSocketCounts{MeanOpen: 200}}
	for name, perHour := range map[string]float64{callsRead: 36_000, callsComment: 3000, callsUpload: 300} {
		method, route, _ := strings.Cut(name, " ")
		r := callsMixRoute(name, perHour, production[mixKey{method, route}].calls())
		doc.Routes = append(doc.Routes, r)
		sent := int64(5 * perHour)
		record.Entries = append(record.Entries, mixEntryRecord{Name: name, Method: method, Route: route, Family: r.Family, Kind: r.Kind,
			PerSecond: perHour / 360, RequestsPerDay: perHour * 24, Offered: sent, Sent: sent, Answered: sent})
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	record.MixSHA256 = sha256Hex(b)
	for name, content := range map[string][]byte{"mix-2026-11-30.json": b, "final-metrics-pod.log": []byte(log.String())} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &record})
	readAssembledInput(t, dir)
	judge := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen(append([]string{"judge", "-step", dir}, args...), &stdout, &stderr)
		return code, stderr.String()
	}
	read := func() (judgedCalls, string) {
		md, err := os.ReadFile(filepath.Join(dir, reportMarkdownFile))
		if err != nil {
			t.Fatal(err)
		}
		return readTestJSON[judgedCalls](t, filepath.Join(dir, reportFile)), string(md)
	}
	uploadLine := "load.route." + callsUpload

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-explained", "uploads=small files"}, "is not a method and a pattern"},
		{[]string{"-explained", callsUpload}, "needs one line of text"},
		{[]string{"-explained", callsUpload + "= "}, "needs one line of text"},
		{[]string{"-explained", callsUpload + "=one\ntwo"}, "needs one line of text"},
		{[]string{"-explained", callsUpload + "=one", "-explained", callsUpload + "=two"}, "is explained twice"},
		{[]string{"-explained", callsCreate + "=short texts"}, "is no route that the report compares"},
	} {
		if code, said := judge(c.args...); code != exitJudgeUsage || !strings.Contains(said, "-explained") || !strings.Contains(said, c.want) {
			t.Errorf("%q: the judge exits %d saying %q, want %d and %q", c.args, code, said, exitJudgeUsage, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, reportFile)); !os.IsNotExist(err) {
		t.Fatalf("a refused -explained left a %s (%v)", reportFile, err)
	}

	code, said := judge()
	if code == exitAllPass || code > exitUnmeasured {
		t.Fatalf("the judge exits %d, want a judged run that does not pass: %s", code, said)
	}
	rep, md := read()
	want := []string{"lighter than production: " + callsUpload + ", median db_calls, 0.410", "lighter than production: " + callsUpload + ", p95 db_calls, 0.309"}
	var named []string
	for _, l := range rep.RouteCalls.Lighter {
		named = append(named, l.String())
	}
	if !slices.Equal(named, want) || len(rep.RouteCalls.Routes) != 3 {
		t.Errorf("%s names %q of %d routes, want %q of 3", reportFile, named, len(rep.RouteCalls.Routes), want)
	}
	if list := "\n- " + strings.Join(want, "\n- ") + "\n\n"; !strings.Contains(md, list) || strings.Count(md, "- lighter than production:") != 2 {
		t.Errorf("%s does not name the upload route alone, as %q:\n%s", reportMarkdownFile, list, md)
	}
	var logged bytes.Buffer
	logLighterRoutes(newLogger("judge", &logged), rep.RouteCalls)
	for _, line := range want {
		if !strings.Contains(logged.String(), line+"\n") {
			t.Errorf("the judge's log lacks %q: %s", line, &logged)
		}
	}
	row := "| " + callsUpload + " | 40 | 40 | 100 / 41 / **0.410** | 136 / 42 / **0.309** | 558 / 558 / 1.000 | 563 / 563 / 1.000 | "
	if !strings.Contains(md, row+"not yet explained |\n") {
		t.Errorf("%s has no row %q:\n%s", reportMarkdownFile, row, md)
	}
	if m := measureByID(t, rep.Measures, uploadLine); m.State != "pass, not yet explained: lighter than production" {
		t.Errorf("the upload route's own result is %+v, want a pass that is not yet explained", m)
	}
	if m := measureByID(t, rep.Measures, "load.route."+callsComment); m.State != measurePass {
		t.Errorf("the comment route's own result is %+v, want a pass", m)
	}

	if code, said := judge("-explained", callsUpload+"=the run uploads small binary files alone"); code > exitUnmeasured {
		t.Fatalf("with the reason the judge exits %d: %s", code, said)
	}
	rep, md = read()
	if !strings.Contains(md, row+"the run uploads small binary files alone |\n") {
		t.Errorf("%s does not give the reason beside the route:\n%s", reportMarkdownFile, md)
	}
	if m := measureByID(t, rep.Measures, uploadLine); m.State != measurePass || !strings.Contains(m.Reason, "explained: the run uploads small binary files alone") {
		t.Errorf("the explained route's own result is %+v, want a pass with the reason", m)
	}
}
