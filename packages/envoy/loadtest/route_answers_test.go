package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRouteAnswersSetTheRunsMediansBesideProductions(t *testing.T) {
	t.Parallel()
	const route, silent = "POST /api/v1/issues", "GET /api/v1/issues/{key}"
	run := callTallies{
		{method: "POST", route: "/api/v1/issues"}:      {requests: 3, bytes: map[int64]int64{100: 1, 300: 2}, dbCalls: map[int64]int64{7: 3}, dbMs: map[int64]int64{4: 2, 9: 1}},
		{method: "GET", route: "/api/v1/issues/{key}"}: {requests: 2},
	}
	mix := &mixDocument{Routes: []mixRoute{{Method: "POST", Route: "/api/v1/issues", Calls: &mixRouteCalls{AnswerBytes: &mixSpread{P50: 250}, DBCalls: &mixSpread{P50: 6}}}}}
	n := func(v int64) *int64 { return &v }
	for _, tt := range []struct {
		name       string
		production map[string]productionRouteAnswers
		want       routeAnswers
	}{
		{"the mix's medians alone", nil, routeAnswers{Route: route, Answers: 3,
			Bytes: routeAnswersMedian{Run: n(300), Production: n(250)}, DBCalls: routeAnswersMedian{Run: n(7), Production: n(6)},
			DBMs: routeAnswersMedian{Run: n(4), ProductionWhy: routeAnswersNotGiven}}},
		{"a file of production's", map[string]productionRouteAnswers{route: {Route: route, MedianBytes: n(260), MedianDBMs: n(5)}}, routeAnswers{Route: route, Answers: 3,
			Bytes: routeAnswersMedian{Run: n(300), Production: n(260)}, DBCalls: routeAnswersMedian{Run: n(7), Production: n(6)},
			DBMs: routeAnswersMedian{Run: n(4), Production: n(5)}}},
	} {
		table := routeAnswersOf(reportWindow{}, run, mix, tt.production)
		if len(table.Routes) != 2 || table.Routes[0].Route != silent || !reflect.DeepEqual(table.Routes[1], tt.want) {
			t.Errorf("%s: the table is %+v, want %s and then %+v", tt.name, table.Routes, silent, tt.want)
			continue
		}
		if got := table.Routes[0]; got.Answers != 2 || got.Bytes.Run != nil || got.Bytes.RunWhy != routeAnswersNotLogged || got.Bytes.Production != nil || got.Bytes.ProductionWhy == "" {
			t.Errorf("%s: a route whose lines hold no number and that production has none of gives %+v, want no number and why", tt.name, got)
		}
	}
}

func TestJudgeInputWritesTheRouteTableAndRefusesAFileThatIsNone(t *testing.T) {
	step := judgeInputFixture(t)
	file := filepath.Join(t.TempDir(), "production-answers.json")
	for _, tt := range []struct{ name, text, want string }{
		{"no JSON", `medians`, "is no list of routes"},
		{"another field", `[{"route": "GET /api/v1/search", "p50": 3}]`, "is no list of routes"},
		{"a route without its method", `[{"route": "/api/v1/search", "median_bytes": 3}]`, "route 1 is not a method and a pattern"},
		{"a route twice", `[{"route": "GET /api/v1/search"}, {"route": "GET /api/v1/search"}]`, "gives GET /api/v1/search twice"},
		{"a number below 0", `[{"route": "GET /api/v1/search", "median_db_ms": -1}]`, "a number below 0"},
		{"a list of the medians", `[{"route": "GET /api/v1/search", "median_bytes": 3, "median_db_ms": 2, "median_db_calls": 1}]`, ""},
	} {
		if err := os.WriteFile(file, []byte(tt.text), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code, _ := runLoadgen([]string{"judge-input", "-step", step, "-production-answers", file}, &stdout, &stderr)
		_, err := os.Stat(filepath.Join(step, routeAnswersFile))
		if tt.want == "" && (code != 0 || err != nil) || tt.want != "" && (code == 0 || err == nil || !strings.Contains(stderr.String(), tt.want)) {
			t.Errorf("%s: judge-input exited %d and said %q (%s: %v), want %q", tt.name, code, stderr.String(), routeAnswersFile, err, tt.want)
		}
	}
}
