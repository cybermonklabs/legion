package evals

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// goldenComputeFiles are the reports the base's Legion metrics computation (metrics.Compute, which
// this branch deleted) answers over one legiontest history, one file per window holding the three
// scopes' reports. They are 8f6e8562's answers, recorded on a checkout of that base head with the
// seeder (legion/legiontest) of 02a7b3c6 and the recorder legion/metrics/golden_record_test.go of
// 8a78cf55, which this branch has since deleted. They were 02a7b3c6's answers until the base
// changed its rules on purpose (8beac41a07: retro is on the implementer's bar, a handoff starts
// the work time only of an issue no worker wrote on, an issue first observed in flight keeps its
// earlier phases; 687c7048d5: after a send-back a role's first event starts no phase), so the
// oracle is the base's own code over the same history. The base's later rules (2eed8f979e: an
// issue Dispatch observed stays a Legion issue; 22bd759ecb: a null phase mark ends no phase;
// e2a409a4f5: an issue the daemon drops keeps the slot it held; 9f994275a7: an hour out of the
// workflow before the close is outside the work time and on no bar) moved no value of this
// history, which holds no null phase mark, no reopen, no `triage` write inside a work time and no
// `done` observed before a close. So 8f6e8562 answers what 52bd50f0 did, value for value, and
// adds each work-time row's out_of_workflow_hours, 0 for every issue, which no Legion eval reads.
var goldenComputeFiles = filepath.Join("..", "legion", "metrics", "testdata", "golden_compute", "*.json")

// goldenReports is one golden file.
type goldenReports struct {
	Head string `json:"head"`
	Spec struct {
		Project string    `json:"project"`
		Trees   int       `json:"trees"`
		Now     time.Time `json:"now"`
	} `json:"spec"`
	Window struct {
		Name string    `json:"name"`
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"window"`
	Scopes  []metrics.Scope         `json:"scopes"`
	Reports map[string]goldenReport `json:"reports"`
}

// goldenReport is one scope's report in the shape the base head's route wrote it, in the fields
// a comparison of the Legion folds with those reports reads (#3976's, which Slice 6 brings): the
// issues that finished, the work time with its table of issues, the seven bars and the idle
// share, the rework figures with their table, and the splitting weeks, table and root figures.
// No test of this head reads them: the seed reads the files' spec and window alone.
type goldenReport struct {
	Finished int `json:"finished"`
	WorkTime struct {
		MedianHours float64 `json:"median_hours"`
		P90Hours    float64 `json:"p90_hours"`
		Issues      []struct {
			Key         string     `json:"key"`
			Root        bool       `json:"root"`
			StartedAt   time.Time  `json:"started_at"`
			ClosedAt    time.Time  `json:"closed_at"`
			MergedAt    *time.Time `json:"merged_at"`
			Hours       float64    `json:"hours"`
			ParkedHours float64    `json:"parked_hours"`
			QueuedHours float64    `json:"queued_hours"`
		} `json:"issues"`
	} `json:"work_time"`
	PhaseTime struct {
		Bars []struct {
			Role                string           `json:"role"`
			Hours               float64          `json:"hours"`
			Issues              int              `json:"issues"`
			MedianHoursPerIssue float64          `json:"median_hours_per_issue"`
			Segments            metrics.Segments `json:"segments"`
		} `json:"bars"`
		IdleShare float64 `json:"idle_share"`
	} `json:"phase_time"`
	Rework struct {
		MedianReviewRounds          float64 `json:"median_review_rounds"`
		SentBackShare               float64 `json:"sent_back_share"`
		HoursAfterFirstReview       float64 `json:"hours_after_first_review"`
		MedianHoursAfterFirstReview float64 `json:"median_hours_after_first_review"`
		Issues                      []struct {
			Key                         string  `json:"key"`
			ReviewRounds                int     `json:"review_rounds"`
			SentBack                    bool    `json:"sent_back"`
			ImplementingHoursAfterFirst float64 `json:"implementing_hours_after_first_review"`
			TestingHoursAfterFirst      float64 `json:"testing_hours_after_first_review"`
		} `json:"issues"`
	} `json:"rework"`
	Splitting struct {
		Weeks []struct {
			Week     time.Time      `json:"week"`
			Filed    map[string]int `json:"filed"`
			Finished int            `json:"finished"`
		} `json:"weeks"`
		Filed []struct {
			Key        string    `json:"key"`
			At         time.Time `json:"at"`
			Class      string    `json:"class"`
			Filer      string    `json:"filer"`
			FilerIssue string    `json:"filer_issue"`
			FilerPhase string    `json:"filer_phase"`
		} `json:"filed"`
		FinishedRoots                int     `json:"finished_roots"`
		ChildrenPerRoot              float64 `json:"children_per_root"`
		MedianHoursRootsWithChildren float64 `json:"median_hours_roots_with_children"`
		MedianHoursRootsNoChildren   float64 `json:"median_hours_roots_without_children"`
	} `json:"splitting"`
}

// seedGoldenLegionHistory writes into r's database the history the golden reports were recorded
// over, with its facts and filings stored as the facts consumer stores them, and answers the
// golden windows, the history's project and its first observations.
func seedGoldenLegionHistory(t *testing.T, r rig) ([]goldenReports, string, LegionSince) {
	t.Helper()
	files, err := filepath.Glob(goldenComputeFiles)
	if err != nil || len(files) == 0 {
		t.Fatalf("list %s: %d files, %v", goldenComputeFiles, len(files), err)
	}
	windows := make([]goldenReports, 0, len(files))
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		var window goldenReports
		if err := json.Unmarshal(raw, &window); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
		if len(windows) > 0 && window.Spec != windows[0].Spec {
			t.Fatalf("%s was recorded over %+v and %s over %+v, want one history", file, window.Spec, files[0], windows[0].Spec)
		}
		windows = append(windows, window)
	}
	spec := windows[0].Spec

	ctx := t.Context()
	pool := r.database.Pool
	fixture := legiontest.Seed(t, pool, legionseed.Spec{Project: spec.Project, Trees: spec.Trees, Now: spec.Now})
	project := fixture.Project
	rows, filings, err := legionfacts.ComputeProject(ctx, pool, project, spec.Now)
	if err != nil {
		t.Fatalf("compute the facts of %s: %v", project, err)
	}
	if _, err := legionfacts.WriteProject(ctx, pool, legionfacts.ProjectWrite{Project: project, Rows: rows, Whole: true}); err != nil {
		t.Fatalf("write the facts of %s: %v", project, err)
	}
	if err := legionfacts.WriteFilings(ctx, pool, legionfacts.FilingsWrite{Project: project, Filings: filings, Whole: true}); err != nil {
		t.Fatalf("write the filings of %s: %v", project, err)
	}
	since, err := r.registry.ReadLegionSince(ctx, project)
	if err != nil {
		t.Fatalf("read the first observations of %s: %v", project, err)
	}
	return windows, project, since
}

// goldenLegionDays is the first day of the golden windows and the end of the last.
func goldenLegionDays(windows []goldenReports) (first, last time.Time) {
	first, last = windows[0].Window.From, windows[0].Window.To
	for _, window := range windows {
		first, last = minTime(first, window.Window.From), maxTime(last, window.Window.To)
	}
	return first, last
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func showValue(value *float64) string {
	if value == nil {
		return "no value"
	}
	return fmt.Sprint(*value)
}
