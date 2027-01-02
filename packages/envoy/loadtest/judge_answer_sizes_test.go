package main

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func answersOf(route string, answers, p50, p90, p95 int64) routeAnswerSize {
	return routeAnswerSize{Method: http.MethodGet, Route: route, Answers: answers, P50: p50, ProductionP50: 700,
		Succeeded: succeededSizes{Answers: answers, P50: p50, P90: p90, P95: p95, DecodedP50: 5 * p50, DecodedP90: 5 * p90, DecodedP95: 5 * p95}}
}

func hourOf(route string, p50, p90 int64) *hourAnswers {
	return &hourAnswers{File: "items.json", Hour: winStart, Routes: []hourRouteAnswers{{Method: http.MethodGet, Route: route, Lines: 100, P50: p50, P90: p90, P95: 3 * p90}}}
}

func TestTheAnswerSizesAreHeldToTheReplayedHour(t *testing.T) {
	t.Parallel()
	const named = "GET " + busyRoute + ", 100.0% of the requests: "
	withoutCalls := func(in *judgeInput, day mixBytes) {
		in.HourAnswers = nil
		for i := range in.Plan.Doc.Routes {
			in.Plan.Doc.Routes[i].Calls, in.Plan.Doc.Routes[i].AnswerBytes = nil, day
		}
	}
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		source answerSizeSource
		sizes  string
		note   string
	}{
		{"the items file's p90 goes before each other size", func(*judgeInput) {}, answerSizesOfItems, "median 1500 bytes against 4000, p90 2500 against 9000",
			"the hour's items file: 1 route (items.json), the answers with success of the hour from 2026-12-01T12:00:00Z. The file does not say"},
		{"the items file says how it counts clients without gzip", func(in *judgeInput) {
			in.HourAnswers.NoGzip = &mixNoGzip{Products: []string{"curl", "https-probe"}, Ratio: 3.45}
		},
			answerSizesOfItems, "median 1500 bytes against 4000, p90 2500 against 9000", "curl, https-probe take no gzip, so each of their answers is counted at its size / 3.45, which is an estimate."},
		{"the items file counts each answer as it was sent", func(in *judgeInput) {
			in.HourAnswers.NoGzip = &mixNoGzip{Products: []string{"curl"}, Ratio: 3.45, AsSent: true}
		},
			answerSizesOfItems, "median 1500 bytes against 4000, p90 2500 against 9000", "Each answer is counted as it was sent, and the run reads each item without gzip for the share of its requests that the file gives, or for its route's"},
		{"a route with no answer in the items file", func(in *judgeInput) { in.HourAnswers.Routes[0].Lines = 0 }, answerSizesOfCalls, "median 1500 bytes against 1000, p95 3500 against 2000",
			"the load file's calls: 1 route, the answers with success of the replayed hour. They hold the answers to curl and to Python-urllib too"},
		{"no items file", func(in *judgeInput) { in.HourAnswers = nil }, answerSizesOfCalls, "median 1500 bytes against 1000, p95 3500 against 2000", "It gives a p95 and no p90."},
		{"neither", func(in *judgeInput) { withoutCalls(in, mixBytes{P50: 500, P95: 3000}) }, answerSizesOfDay, "median 1500 bytes against 500, p95 3500 against 3000",
			"the day's sample: 1 route, since no file gives the hour's sizes of it."},
		{"a mix file that the run did not drive", func(in *judgeInput) { in.HourAnswers, in.Plan.SHA256 = nil, "another" }, answerSizesOfDay, "median 1500 bytes against 700", "the day's sample: 1 route"},
	} {
		in := tenfoldLoad()
		in.AnswerSizes, in.HourAnswers = []routeAnswerSize{answersOf(busyRoute, 1000, 1500, 2500, 3500)}, hourOf(busyRoute, 4000, 9000)
		c.change(&in)
		r := in.comparedAnswers()[0]
		if r.Source != c.source || !r.compared() || r.sizes() != c.sizes || r.String() != named+c.sizes+"; no reason given" {
			t.Errorf("%s: the route compares as %q from %q, want %q from %q", c.name, r, r.Source, c.sizes, c.source)
		}
		if md := renderReportMarkdown(judgeReport(in, reportRun{}, nil)); !strings.Contains(md, c.note) {
			t.Errorf("%s: the report does not say %q:\n%s", c.name, c.note, md)
		}
	}
	in := tenfoldLoad()
	in.AnswerSizes = []routeAnswerSize{answersOf(busyRoute, 1000, 1500, 2500, 3500)}
	in.AnswerSizes[0].ProductionP50 = 0
	withoutCalls(&in, mixBytes{})
	if s := in.answerSizesReport(nil); s.Compared != 0 || s.NotCompared != 1 || s.NotComparedShare != 1 || len(s.MetLimits) != 0 ||
		!strings.HasSuffix(s.sum(), "; no file gives production's size for 1 route, with 100.0% of the requests") {
		t.Errorf("a route with no size of production's gives %+v, %q; want it counted as not compared", s, s.sum())
	}
}

func TestAnAnswerSizeIsInsideFromHalfToTwiceProductions(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		p50, p90 int64
		outside  bool
	}{
		{1000, 4000, false}, {500, 2000, false}, {499, 2000, true}, {500, 1999, true}, {2000, 8000, false}, {2001, 8000, true}, {2000, 8001, true},
	} {
		in := judgeInput{AnswerSizes: []routeAnswerSize{answersOf(busyRoute, 10, c.p50, c.p90, 0)}, HourAnswers: hourOf(busyRoute, 1000, 4000)}
		if got := in.comparedAnswers()[0].outside(); got != c.outside {
			t.Errorf("a median of %d and a p90 of %d against 1000 and 4000: outside is %t, want %t", c.p50, c.p90, got, c.outside)
		}
	}
	old := answersOf(busyRoute, 10, 400, 0, 0)
	old.Succeeded = succeededSizes{}
	if r := (judgeInput{AnswerSizes: []routeAnswerSize{old}, HourAnswers: hourOf(busyRoute, 1000, 4000)}).comparedAnswers()[0]; !r.outside() || r.sizes() != "median 400 bytes against 1000" {
		t.Errorf("a record that holds no p90 compares as %+v, want its median of every answer alone", r)
	}
}

func TestTheFirstLinesNameEachLargeRouteOfAnotherAnswerSize(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	in.AnswerSizes = []routeAnswerSize{answersOf(busyRoute, 970, 3000, 9000, 9000), answersOf(smallRoute, 11, 100, 100, 100), answersOf(rareRoute, 10, 100, 100, 100), answersOf(searchRoute, 9, 1000, 2000, 2000)}
	in.Explained = explainedRoutes{"GET " + busyRoute: "the copy's issues are long"}
	s := in.answerSizesReport(nil)
	var b strings.Builder
	renderAnswerSizesFirst(&b, s)
	want := "**The run does not answer 2 routes with production's size**, each with more than 1% of its requests (bytes as sent, the run's against production's):\n\n" +
		"- GET " + busyRoute + ", 97.0% of the requests: median 3000 bytes against 1000, p95 9000 against 2000; the copy's issues are long\n" +
		"- GET " + smallRoute + ", 1.1% of the requests: median 100 bytes against 1000, p95 100 against 2000; no reason given\n\n" +
		"Answer sizes: 1 of the 4 routes compared, with 0.9% of the run's requests, answer with between half and twice production's size in the median and the p95 (production gives no p90); " +
		"of the 2 of them with more than 1% of the requests each, 0 do.\n\n"
	if b.String() != want {
		t.Errorf("the first lines are\n%s\nwant\n%s", b.String(), want)
	}
	if s.Compared != 4 || s.Inside != 1 || math.Abs(s.InsideShare-0.009) > 1e-9 || s.Large != 2 || s.LargeInside != 0 {
		t.Errorf("the report counts %+v, want 1 of 4 routes inside with 0.9%% of the requests, and none of the 2 large", s)
	}
	b.Reset()
	if renderAnswerSizesMarkdown(&b, s); !strings.Contains(b.String(), "| GET "+rareRoute+" | 1.0% | 10 |") || strings.Contains(b.String(), "| GET "+searchRoute+" |") {
		t.Errorf("the table does not hold the small route outside the bounds, or it holds the small route inside them:\n%s", b.String())
	}
}

func TestALimitMetOnAnswersOfAnotherSizeIsNamedAndFailsNoRun(t *testing.T) {
	t.Parallel()
	measures, rep, markdown := stepOfAnswerSizes(t, []routeAnswerSize{shortIssueRead, evenProjects})
	control, _, _ := stepOfAnswerSizes(t, []routeAnswerSize{evenProjects})
	const met = "family.issue-read.read.p95"
	if m := measureByID(t, measures, met); m.State != measurePass || !m.Gated {
		t.Fatalf("%s is %+v, want a gated pass, or this test shows nothing", met, m)
	}
	code, named := reportExit(measures)
	if wantCode, want := reportExit(control); code != wantCode || !slices.Equal(named, want) {
		t.Errorf("the run exits %d naming %q, want %d and %q, as with answers of production's size", code, named, wantCode, want)
	}
	limits := rep.AnswerSizes.MetLimits
	if !slices.Contains(limits, met) {
		t.Errorf("the met limits are %q, want %s among them", limits, met)
	}
	for _, id := range limits {
		if m := measureByID(t, measures, id); !m.Gated || m.State != measurePass || !strings.Contains(m.Reason, shortIssueReadNamed) {
			t.Errorf("the met limit %s is %+v, want a gated pass that names the route", id, m)
		}
	}
	if line := "These met limits rest on answers of another size: " + strings.Join(limits, ", ") + ".\n"; !strings.Contains(markdown, line) {
		t.Errorf("the report does not say %q:\n%s", line, markdown)
	}
}

func TestAReasonIsTakenForARouteOfAnotherAnswerSize(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	reason := explainedRoutes{"GET " + smallRoute: "the copy's comments are short"}
	if err := in.checkExplained(reason); err == nil {
		t.Fatalf("with no answer size the judge takes a reason for GET %s, which is in no table of the report", smallRoute)
	}
	in.AnswerSizes = []routeAnswerSize{answersOf(smallRoute, 10, 100, 100, 100)}
	if err := in.checkExplained(reason); err != nil {
		t.Errorf("the judge takes no reason for a route whose answer sizes it compares: %v", err)
	}
	if err := in.checkExplained(explainedRoutes{"GET /api/v1/none": "a slip"}); err == nil || !strings.Contains(err.Error(), "GET /api/v1/none is no route that the report compares") {
		t.Errorf("for a route that the run never sent the judge says %v, want a refusal", err)
	}
}

func TestJudgeInputTakesTheHoursAnswerSizesFromTheItemsFile(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	items := filepath.Join(t.TempDir(), "hour.json")
	write := func(hour time.Time) {
		text := fmt.Sprintf(`{"schema": 1, "hour": %q, "lines": 100, "complete": true, "no_gzip": {"products": ["curl"], "ratio": 3.45}, "routes": [
			{"method": "GET", "route": %q, "requests": 100, "holes": ["key"], "answers": {"lines": 90, "p50": 4000, "p90": 9000, "p95": 12000}, "items": [[["PLANTED-7"], 60, 4000], [["PLANTED-8"], 40, 4000, 10]]}]}`, hour.Format(time.RFC3339), busyRoute)
		if err := os.WriteFile(items, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(winStart)
	if err := runJudgeInput([]string{"-step", dir, "-" + mixItemsFlag, items}); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := in.HourAnswers
	if h == nil || h.File != "hour.json" || !h.Hour.Equal(winStart) || h.NoGzip == nil || h.NoGzip.Ratio != 3.45 ||
		!slices.Equal(h.Routes, []hourRouteAnswers{{Method: http.MethodGet, Route: busyRoute, Lines: 90, P50: 4000, P90: 9000, P95: 12000}}) {
		t.Errorf("judge-input.json holds the hour's sizes %+v, want those of the file", h)
	}
	if b, err := os.ReadFile(filepath.Join(dir, judgeInputFile)); err != nil || strings.Contains(string(b), "PLANTED-") {
		t.Errorf("judge-input.json holds an item of the file (%v)", err)
	}

	writeJudgeStepJSON(t, dir, "mix-2026-11-30.json", agentsMix(10))
	write(winStart.Add(time.Hour))
	if err := runJudgeInput([]string{"-step", dir, "-" + mixItemsFlag, items}); err == nil || !strings.Contains(err.Error(), "is of the hour from 2026-12-01T13:00:00Z, and the load is of the hour from 2026-12-01T12:00:00Z") {
		t.Errorf("with the items of another hour judge-input says %v, want a refusal", err)
	}
}

func TestAMovedRoutesAnswersAreHeldToItsOldAddressInTheHour(t *testing.T) {
	t.Parallel()
	const moved = "/api/v2/issues/{key}"
	size := answersOf(moved, 1000, 3000, 9000, 9000)
	size.MovedFrom = "GET " + busyRoute
	for _, c := range []struct {
		hour *hourAnswers
		want string
	}{
		{hourOf(busyRoute, 4000, 10000), "median 3000 bytes against 4000, p90 9000 against 10000"},
		{nil, "median 3000 bytes against 1000, p95 9000 against 2000"},
	} {
		in := tenfoldLoad()
		in.AnswerSizes, in.HourAnswers = []routeAnswerSize{size}, c.hour
		r := in.comparedAnswers()[0]
		if r.Route != "GET "+moved || r.sizes() != c.want || !strings.HasPrefix(r.String(), "GET "+moved+" (the mix's GET "+busyRoute+"), ") {
			t.Errorf("the moved route compares as %q, want %q under both addresses", r, c.want)
		}
	}
}
