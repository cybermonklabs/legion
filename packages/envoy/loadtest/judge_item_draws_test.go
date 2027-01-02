package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestTheReportGivesTheStandInsOfEachRoute(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned}, ItemsFile: &mixItemsSource{Name: "items.json", Hour: "2026-12-01T12:00:00Z"},
		ItemDraws: []routeItemDraw{
			{Method: "GET", Route: "/api/v1/held", Items: 9, Requests: 400},
			{Method: "GET", Route: "/api/v1/few", Items: 50, StandInItems: 5, Requests: 200, StandInRequests: 20},
			{Method: "GET", Route: "/api/v1/many", Items: 10, StandInItems: 4, Requests: 300, StandInRequests: 60},
			{Method: "POST", Route: "/api/v1/writes", Items: 8, StandInItems: 1, Requests: 80, StandInRequests: 10},
			{Method: "POST", Route: "/api/v1/writes", Kind: "close", Items: 8, StandInItems: 8, Requests: 80, StandInRequests: 80},
			{Method: "GET", Route: "/api/v1/asked", ItemsOf: "GET /api/v1/issues/{key}", Items: 50, StandInItems: 5, Requests: 20, StandInRequests: 10},
			{Method: "GET", Route: "/api/v1/none", Requests: 30, FellBack: "the copy holds none of its items"},
		}}})
	readAssembledInput(t, dir)
	rep, md, _ := judgeStep(t, dir)
	if len(rep.Run.ItemDraws) != 7 || rep.Run.ItemsFile == nil || rep.Run.ItemsFile.Name != "items.json" {
		t.Errorf("report.json holds the draws %+v of %+v, want the 7 rows and their file", rep.Run.ItemDraws, rep.Run.ItemsFile)
	}
	if sum := "By the hour's own counts, 9.7% of the 1030 requests of these routes go to a stand-in.\n"; !strings.Contains(md, sum) {
		t.Errorf("the report does not say %q:\n%s", sum, md)
	}
	rows := strings.Join([]string{
		"| GET /api/v1/many | 10 | 4 | 300 | 60 | 20.0% |  |",
		"| GET /api/v1/none | 0 | 0 | 30 | 0 | 0.0% | the copy holds none of its items |",
		"| GET /api/v1/few | 50 | 5 | 200 | 20 | 10.0% |  |",
		"| POST /api/v1/writes | 8 | 1 | 80 | 10 | 12.5% |  |",
		"| POST /api/v1/writes, close | 8 | 8 | 80 | 80 | 100.0% |  |",
		"| GET /api/v1/asked | 50 | 5 | 20 | 10 | 50.0% | draws what its query names from the items of GET /api/v1/issues/{key} |",
	}, "\n")
	if !strings.Contains(md, rows+"\n") || strings.Contains(md, "/api/v1/held") {
		t.Errorf("the report's stand-ins are not\n%s\nand no route without one:\n%s", rows, md)
	}
}

func TestTheStandInTableStaysShort(t *testing.T) {
	t.Parallel()
	var draws []routeItemDraw
	for i := range itemDrawRows + 3 {
		draws = append(draws, routeItemDraw{Method: "GET", Route: fmt.Sprintf("/r%d/", i), Items: 1, StandInItems: 1, Requests: 100, StandInRequests: int64(i + 1)})
	}
	var b strings.Builder
	renderItemDrawsMarkdown(&b, draws)
	if got := b.String(); strings.Count(got, "| GET ") != itemDrawRows || strings.Contains(got, "/r2/") || !strings.Contains(got, "\n3 routes more with a stand-in or a note, each with fewer requests to it, in report.json `run.item_draws`.\n") {
		t.Errorf("the table of %d routes is\n%s\nwant the %d with the most requests to a stand-in and the number of the others", len(draws), got, itemDrawRows)
	}
	b.Reset()
	if renderItemDrawsMarkdown(&b, nil); b.Len() != 0 {
		t.Errorf("a run that drew from no items file gets %q", b.String())
	}
}
