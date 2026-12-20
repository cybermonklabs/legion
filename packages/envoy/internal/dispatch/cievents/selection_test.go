package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
)

// SelectionInput gives the selection each run the record holds, field by field, and for each
// check-run name the gap of the record that touches it, worded with its suite: a name no gap
// touches reads none, so its runs decide. A head the record holds no row of touches every name, so
// missing evidence reads unread, never absent. Mutants: a gap read as one mark of the whole head
// (CodeQL reads touched; fails); the runs left out (fails); a head with no row read as holding no
// gap (fails).
func TestTheSelectionInputCarriesTheRecordsRunsAndEachNamesGap(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 18, 9, 58, 0, 0, time.UTC)
	completed := started.Add(2 * time.Minute)
	unitURL := "https://github.com/acme/widgets/actions/runs/1/job/100"
	codeQLURL := "https://github.com/acme/widgets/runs/200"
	head := Head{
		Known: true,
		Runs: []cievidence.CheckRun{
			{
				ID: 100, AppID: 15368, AppSlug: "github-actions", Name: "unit-tests", Status: cievidence.RunCompleted,
				Conclusion: cievidence.ConclusionFailure, StartedAt: started, CompletedAt: completed, URL: unitURL,
				CheckSuiteID: 9001, Output: cievidence.Output{Title: "2 tests failed"},
			},
			{
				ID: 200, AppID: 57789, AppSlug: "github-advanced-security", Name: "CodeQL", Status: cievidence.RunInProgress,
				StartedAt: started, URL: codeQLURL, CheckSuiteID: 9002,
			},
		},
		Missing: []Gap{{SuiteID: 9001, Name: "unit-tests", Reason: GapUnresolved}},
	}
	input := SelectionInput(head)
	want := []cichecks.Run{
		{
			ID: 100, Name: "unit-tests", AppID: 15368, AppSlug: "github-actions", SuiteID: 9001, Status: "completed",
			Conclusion: "failure", StartedAt: started, CompletedAt: completed, URL: unitURL,
		},
		{
			ID: 200, Name: "CodeQL", AppID: 57789, AppSlug: "github-advanced-security", SuiteID: 9002, Status: "in_progress",
			StartedAt: started, URL: codeQLURL,
		},
	}
	if !reflect.DeepEqual(input.Runs, want) {
		t.Errorf("SelectionInput carries the runs\n%+v\nwant\n%+v", input.Runs, want)
	}
	if input.Unread == nil {
		t.Fatal("SelectionInput gives no gap of any name")
	}
	if reason, touched := input.Unread("unit-tests"); !touched || !strings.Contains(reason, "9001") {
		t.Errorf("unit-tests, which an unresolved run touches, reads touched %t for %q; want touched, naming suite 9001", touched, reason)
	}
	if reason, touched := input.Unread("CodeQL"); touched {
		t.Errorf("CodeQL, which no gap touches, reads touched for %q", reason)
	}
	empty := SelectionInput(Head{})
	if empty.Unread == nil {
		t.Fatal("SelectionInput of a head with no row gives no gap")
	}
	if reason, touched := empty.Unread("unit-tests"); !touched || reason == "" {
		t.Errorf("a head the record holds no row of reads touched %t for %q; want every name touched, with a reason", touched, reason)
	}
}
