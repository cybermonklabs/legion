package main

import (
	"reflect"
	"strings"
	"testing"
)

// A small route that the server refuses stands in no table of routes, so the report names it by the
// two shares of refusals. A route with single failures, and one that production refuses as often, do not stand there.
func TestTheReportNamesARouteThatOnlyTheRunWasRefused(t *testing.T) {
	t.Parallel()
	in := tenfoldLoad()
	sum := summary{Mix: &mixRecord{}, Requests: requestsSummary{Routes: map[string]routeSummary{}}}
	for _, r := range []struct {
		name     string
		statuses map[string]float64
		answered int
		codes    map[string]int
	}{
		{"GET /api/v1/small", map[string]float64{"2xx": 90, "3xx": 9, "4xx": 1}, 20, map[string]int{"404 NOT_FOUND": 12, "500 INTERNAL": 3, "304": 5}},
		{"GET /api/v1/single", map[string]float64{"2xx": 100}, 1000, map[string]int{"404 NOT_FOUND": 3}},
		{"GET /api/v1/both", map[string]float64{"2xx": 40, "4xx": 60}, 1000, map[string]int{"404 NOT_FOUND": 900}},
		{"GET /api/github/rest/", map[string]float64{"2xx": 100}, 20, map[string]int{"404": 20}},
		{"GET /api/v1/added", nil, 960, map[string]int{"403 FORBIDDEN": 960}},
	} {
		method, route, _ := strings.Cut(r.name, " ")
		if r.statuses != nil {
			in.Plan.Doc.Routes = append(in.Plan.Doc.Routes, mixRoute{Method: method, Route: route, Statuses: r.statuses, InHour: &mixClientCounts{}})
		}
		sum.Mix.Entries = append(sum.Mix.Entries, mixEntryRecord{Name: r.name, Method: method, Route: route,
			Offered: int64(r.answered), Sent: int64(r.answered), Answered: int64(r.answered)})
		sum.Requests.Routes[r.name] = routeSummary{Count: r.answered, Answered: r.answered, Codes: r.codes}
	}
	in.Entries, in.EntryCodes = replayEntries(sum), entryCodes(sum)
	found := in.refusals()
	var named []string
	for _, e := range found.Entries {
		named = append(named, e.Entry)
	}
	if want := []string{"GET /api/github/rest/", "GET /api/v1/added", "GET /api/v1/small"}; !reflect.DeepEqual(named, want) {
		t.Fatalf("the reading names %q, want %q", named, want)
	}
	md := renderReportMarkdown(judgeReport(in, reportRun{}, runJudgeMeasures(in)))
	for _, want := range []string{
		"| GET /api/v1/small | 0.67% | 20 | 75.0% | 1.0% | 404 NOT_FOUND: 12, 500 INTERNAL: 3 | none |",
		"| GET /api/github/rest/ | 0.67% | 20 | 100.0% | 0.0% | 404: 20 | " + mixRefusedReads["GET /api/github/rest/"] + " |",
		"| GET /api/v1/added | 32.00% | 960 | 100.0% | not in the mix file | 403 FORBIDDEN: 960 | none |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the report does not hold the line %s:\n%s", want, md)
		}
	}
	in.Entries = in.Entries[1:3]
	if md := renderReportMarkdown(report{Refusals: in.refusals()}); !strings.Contains(md, "None. A route of the mix would stand here") {
		t.Errorf("the report of a run with no such route does not say so:\n%s", md)
	}
	in.Plan.SHA256 = "another"
	if got := in.refusals(); got.NotCompared == "" || len(got.Entries) != 0 {
		t.Errorf("a plan of another file is compared as %+v, want the reason that it is not", got)
	}
}
