//go:build testhooks

package experiments_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const experimentGradeRepo = "example/manual"

func experimentGradeRow(kind, measure string) telemetry.ExperimentGradeFact {
	return telemetry.ExperimentGradeFact{
		Kind: kind, Project: experimentTestProject, ExperimentID: experimentTestID, RunKey: new(experimentTestRunKey),
		Measure: new(measure),
	}
}

func experimentListing(measure string, from, until time.Time, state, reason string) telemetry.ExperimentGradeFact {
	fact := experimentGradeRow("coverage", measure)
	fact.CoveredFrom, fact.CoveredUntil, fact.ListedAt, fact.State = new(from), new(until), new(until.Add(time.Hour)), new(state)
	if reason != "" {
		fact.Reason = new(reason)
	}
	return fact
}

func experimentGradedRun(measure, runID string, pushed time.Time, functions, points float64) telemetry.ExperimentGradeFact {
	fact := experimentGradeRow("grade", measure)
	fact.State, fact.GradeFailed, fact.RepositoryID, fact.Repo = new(api.ExperimentGradedForTest), new(false), new(uint64(4001)), new(experimentGradeRepo)
	fact.Branch, fact.Commit, fact.RunID, fact.RunAttempt, fact.PushedAt = new("main"), new("c-"+runID), new(runID), new(uint64(1)), new(pushed)
	fact.GradedAt = new(pushed.Add(10 * time.Minute))
	fact.Checked = map[string]*float64{
		"built.functions": new(functions), "built.proofs": new(functions - 1), "built.links": new(3.0), "points": new(points),
	}
	fact.Totals = map[string]*float64{"points": new(100.0), "functions": new(200.0), "proofs": new(190.0), "links": new(50.0)}
	fact.Evidence = map[string]string{"build": api.ExperimentGradeEvidenceOKForTest, "collector": api.ExperimentGradeEvidenceOKForTest}
	return fact
}

func experimentGradeJSON(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(text)
}

// experimentGradesWindow is the grade read of the day from experimentDay, answered in its one
// covering piece.
func experimentGradesWindow(window ...telemetry.ExperimentGradeFact) api.ExperimentGradeReadForTest {
	return experimentGradeOne(experimentDay, experimentDay.Add(24*time.Hour), window...)
}

// experimentGradesBefore is a complete listing of measure over the seven days before the window,
// with runs, answered in its one covering piece.
func experimentGradesBefore(measure string, runs ...telemetry.ExperimentGradeFact) api.ExperimentGradeReadForTest {
	from := experimentDay.Add(-api.ExperimentGradesBeforeDaysForTest * 24 * time.Hour)
	return experimentGradeOne(from, experimentDay, append([]telemetry.ExperimentGradeFact{
		experimentListing(measure, from, experimentDay, api.ExperimentListingCompleteForTest, ""),
	}, runs...)...)
}

// TestAGradedRunsCountsComeFromCheckedWithItsEvidence holds each run's counts to the grader's
// checked counts: the build counts are checked['built.*'] with the build evidence ok, the points
// checked.points with the collector evidence ok, and the totals are the denominators, shown apart
// and never as progress, so checked and total counts that differ each stay as given. Every field
// other than a count is the scoped read's, null included, and needs no reason. Build evidence that
// is not ok, collector evidence that is absent, a checked key that is absent, a failed grade, a
// grade whose failure is not known, and a run in a state that supplies no counts (reopened, choice
// refused) each make their counts null beside the reason, and the state and the store's own reason
// are kept. The control is the run with every evidence ok, whose counts are all known with no
// reason.
func TestAGradedRunsCountsComeFromCheckedWithItsEvidence(t *testing.T) {
	t.Parallel()
	at := experimentDay.Add(time.Hour)
	controlFact := experimentGradedRun("c-throughput", "r1", at, 12, 7)
	controlFact.GradedAt, controlFact.DecisionURL = nil, new("https://example.com/decisions/r1")
	control := api.ExperimentGradeRunOfForTest(controlFact)
	if want := `{"repository_id":4001,"repo":"` + experimentGradeRepo + `","branch":"main","commit":"c-r1","release_slug":null,` +
		`"release_commit":null,"run_id":"r1","run_attempt":1,"pushed_at":"2026-12-26T01:00:00Z","graded_at":null,"loaded_at":null,` +
		`"state":"graded","reason":null,"decision_url":"https://example.com/decisions/r1","build_functions":12,"build_proofs":11,` +
		`"build_links":3,"points":7,"totals":{"points":100,"functions":200,"proofs":190,"links":50}}`; experimentGradeJSON(t, control) != want {
		t.Errorf("control: run = %s,\nwant %s", experimentGradeJSON(t, control), want)
	}
	failedBuild := experimentGradedRun("c-throughput", "r2", at, 12, 7)
	failedBuild.Evidence["build"] = "failed"
	noCollector := experimentGradedRun("c-throughput", "r3", at, 12, 7)
	delete(noCollector.Evidence, "collector")
	noLinks := experimentGradedRun("c-throughput", "r4", at, 12, 7)
	delete(noLinks.Checked, "built.links")
	failed := experimentGradedRun("c-throughput", "r5", at, 12, 7)
	failed.GradeFailed = new(true)
	unknownFailure := experimentGradedRun("c-throughput", "r6", at, 12, 7)
	unknownFailure.GradeFailed = nil
	reopened := experimentGradedRun("c-throughput", "r7", at, 12, 7)
	reopened.State, reopened.Reason = new("reopened"), new("the grade was reopened after a new push")
	refused := experimentGradedRun("c-throughput", "r8", at, 12, 7)
	refused.State, refused.Reason = new("choice refused"), new("the registry refused the run's choice")
	for _, tc := range []struct {
		name                     string
		fact                     telemetry.ExperimentGradeFact
		functions, links, points bool
		reason                   string
	}{
		{"build evidence not ok", failedBuild, false, false, true, `the grade's build evidence is "failed", not ok`},
		{"no collector evidence", noCollector, true, true, false, "the grade gives no collector evidence"},
		{"no built.links", noLinks, true, false, true, "the grade's checked counts lack built.links"},
		{"a failed grade", failed, false, false, false, "the grade failed"},
		{"a grade whose failure is not known", unknownFailure, false, false, false, "whether the grade failed is not known"},
		{"reopened", reopened, false, false, false, "the grade was reopened after a new push"},
		{"choice refused", refused, false, false, false, "the registry refused the run's choice"},
	} {
		run := api.ExperimentGradeRunOfForTest(tc.fact)
		if (run.BuildFunctions != nil) != tc.functions || (run.BuildLinks != nil) != tc.links || (run.Points != nil) != tc.points ||
			run.Reason == nil || !strings.Contains(*run.Reason, tc.reason) || core.Deref(run.State) != core.Deref(tc.fact.State) ||
			core.Deref(run.RunID) != core.Deref(tc.fact.RunID) || core.Deref(run.Commit) != core.Deref(tc.fact.Commit) {
			t.Errorf("%s: run = %s; want build_functions known %t, build_links known %t, points known %t, state %s, "+
				"its run and commit, and a reason holding %q",
				tc.name, experimentGradeJSON(t, run), tc.functions, tc.links, tc.points, core.Deref(tc.fact.State), tc.reason)
		}
	}
}

// TestAMeasuresRunsAreKnownOnlyWhenItsListingIsComplete holds a measure's runs to be known only
// when every listing of it is complete and covers the window: a complete listing with no run is
// an empty known list (0 runs) with no added change beside its reason; no listing, a listing that
// is not complete (its reason kept, such as a chosen resolution awaiting its load, so a missing
// grade reads unknown, never 0), one that starts after the window's start and one that ends before
// its end each leave the runs and the change null beside the reason. A read with no row (no saved
// attempt, registration, attribution or listing), rows of another project or experiment, rows of
// two saved attempts (an ambiguous one), and a read the store refuses each leave the grades unknown
// with no measure, never a measure with no run. The run key differs from the experiment ID in
// every case.
func TestAMeasuresRunsAreKnownOnlyWhenItsListingIsComplete(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	before := experimentGradesBefore("c-throughput")
	run := experimentGradedRun("c-throughput", "r1", from.Add(time.Hour), 12, 7)
	empty := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID,
		experimentGradesWindow(experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, "")), before, from, to)
	if len(empty.Measures) != 1 || empty.Reason != nil || empty.Measures[0].Runs == nil || len(empty.Measures[0].Runs) != 0 ||
		empty.Measures[0].Added != nil || !strings.Contains(core.Deref(empty.Measures[0].Reason), "no graded run in the window") {
		t.Errorf("a complete listing with no run = %s; want 0 runs, known, and no added change beside its reason", experimentGradeJSON(t, empty))
	}
	for _, tc := range []struct {
		name   string
		window []telemetry.ExperimentGradeFact
		reason string
	}{
		{"no listing", []telemetry.ExperimentGradeFact{run}, "no listing of the measure's sources covers the period"},
		{"a listing that is not complete", []telemetry.ExperimentGradeFact{
			experimentListing("c-throughput", from, to, "listing", "the push time of a source is not established"), run,
		}, "the push time of a source is not established"},
		{"a missing grade with no load", []telemetry.ExperimentGradeFact{
			experimentListing("c-throughput", from, to, "awaiting load", "the chosen resolution has no valid load"),
		}, "the chosen resolution has no valid load"},
		{"a listing that starts after the window's start", []telemetry.ExperimentGradeFact{
			experimentListing("c-throughput", from.Add(time.Hour), to, api.ExperimentListingCompleteForTest, ""), run,
		}, "a listing of the measure's sources is not complete over the period"},
		{"a listing that ends before the window's end", []telemetry.ExperimentGradeFact{
			experimentListing("c-throughput", from, to.Add(-time.Hour), api.ExperimentListingCompleteForTest, ""), run,
		}, "a listing of the measure's sources is not complete over the period"},
	} {
		grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, experimentGradesWindow(tc.window...), before, from, to)
		if len(grades.Measures) != 1 || grades.Measures[0].Runs != nil || grades.Measures[0].Added != nil ||
			!strings.Contains(core.Deref(grades.Measures[0].Reason), tc.reason) {
			t.Errorf("%s: grades = %s; want the runs and the added change null beside a reason holding %q",
				tc.name, experimentGradeJSON(t, grades), tc.reason)
		}
	}
	otherExperiment := experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, "")
	otherExperiment.ExperimentID = "exp-xa"
	otherProject := experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, "")
	otherProject.Project = "OTHER"
	otherLaunch := experimentListing("c-time", from, to, api.ExperimentListingCompleteForTest, "")
	otherLaunch.RunKey = new("exp-xb-r2")
	noLaunch := experimentListing("c-time", from, to, api.ExperimentListingCompleteForTest, "")
	noLaunch.RunKey = nil
	for _, tc := range []struct {
		name   string
		window api.ExperimentGradeReadForTest
		reason string
	}{
		{"no row: no saved attempt", experimentGradesWindow(), "the scoped grade read lists no measure of the experiment in the window"},
		{"rows of another experiment", experimentGradesWindow(run, otherExperiment), "another project or experiment"},
		{"rows of another project", experimentGradesWindow(run, otherProject), "another project or experiment"},
		{"rows of two saved attempts", experimentGradesWindow(experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, ""), run, otherLaunch),
			"more than one saved attempt"},
		{"a row of no saved attempt", experimentGradesWindow(experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, ""), run, noLaunch),
			"more than one saved attempt, or to none"},
		{"a refused read", *api.NewExperimentGradeReadForTest(api.ExperimentGradeReadFieldsForTest{Reason: "the store refuses Dispatch's reader the scoped grade read"}),
			"the store refuses Dispatch's reader the scoped grade read"},
	} {
		grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, tc.window, before, from, to)
		if grades.Measures == nil || len(grades.Measures) != 0 || !strings.Contains(core.Deref(grades.Reason), tc.reason) {
			t.Errorf("%s: grades = %s; want no measure beside a reason holding %q", tc.name, experimentGradeJSON(t, grades), tc.reason)
		}
		if strings.Contains(experimentGradeJSON(t, grades), "waiting") {
			t.Errorf("%s: grades = %s; want no waiting state", tc.name, experimentGradeJSON(t, grades))
		}
	}
}

// TestTheAddedChangeIsTheSignedDifferenceOfItsEnds holds a measure's added change to the signed
// difference of each count from its first run to its last, never a sum of increases: the last is
// the window's newest graded run and the first is before, the newest graded run of a complete
// listing of the seven days before the window, so a baseline of 8 built functions followed by 11
// and then 9 gives +1, and a fall gives a negative number. from and through are the two runs' push
// times. A run that is not graded is neither end. With no graded run before the window, the change
// starts at the window's oldest graded run and does not cover the window, and before's reason is
// named; with one graded run then, or with no graded run in the window, added is null beside the
// reason, never 0. A count unknown at either end makes only its own member null, named in the
// measure's reason, and no other run stands in. The runs are ordered by push time, then grading
// time, workflow run and attempt, so the input in reverse order, and two runs that share a grading
// time, give the same answer. A second run whose totals are unchanged and whose checked counts are
// higher keeps both as given.
func TestTheAddedChangeIsTheSignedDifferenceOfItsEnds(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	listing := experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, "")
	baseline := experimentGradedRun("c-throughput", "b1", from.Add(-2*time.Hour), 8, 5)
	first := experimentGradedRun("c-throughput", "w1", from.Add(time.Hour), 11, 9)
	last := experimentGradedRun("c-throughput", "w2", from.Add(5*time.Hour), 9, 6)
	reopened := experimentGradedRun("c-throughput", "w3", from.Add(6*time.Hour), 99, 99)
	reopened.State = new("reopened")
	measure := func(window []telemetry.ExperimentGradeFact, before api.ExperimentGradeReadForTest) api.ExperimentGradeMeasureReadForTest {
		t.Helper()
		grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, experimentGradesWindow(window...), before, from, to)
		if len(grades.Measures) != 1 {
			t.Fatalf("grades = %s, want one measure", experimentGradeJSON(t, grades))
		}
		return grades.Measures[0]
	}
	rows := []telemetry.ExperimentGradeFact{listing, first, last, reopened}
	got := measure(rows, experimentGradesBefore("c-throughput", baseline))
	if want := `{"build_functions":1,"points":1,"from":"2026-12-25T22:00:00Z","through":"2026-12-26T05:00:00Z","covers_window":true}`; experimentGradeJSON(t, got.Added) != want ||
		got.Before == nil || core.Deref(got.Before.RunID) != "b1" || got.Reason != nil {
		t.Errorf("8 then 11 then 9: added = %s, before %s, reason %v; want %s from b1, with no reason",
			experimentGradeJSON(t, got.Added), experimentGradeJSON(t, got.Before), got.Reason, want)
	}
	if run := got.Runs[0]; *run.Totals.Functions != 200 || *run.BuildFunctions != 11 || *got.Before.Totals.Functions != 200 ||
		*got.Before.BuildFunctions != 8 {
		t.Errorf("before = %s, runs = %s; want b1's 8 and w1's higher 11 built functions, each beside its unchanged total 200",
			experimentGradeJSON(t, got.Before), experimentGradeJSON(t, got.Runs))
	}
	reversed := slices.Clone(rows)
	slices.Reverse(reversed)
	if again := measure(reversed, experimentGradesBefore("c-throughput", baseline)); experimentGradeJSON(t, again) != experimentGradeJSON(t, got) {
		t.Errorf("the rows in reverse order = %s, want %s", experimentGradeJSON(t, again), experimentGradeJSON(t, got))
	}
	rise := experimentGradedRun("c-throughput", "w4", from.Add(5*time.Hour), 7, 2)
	rise.GradedAt = last.GradedAt
	tied := measure([]telemetry.ExperimentGradeFact{listing, rise, first, last}, experimentGradesBefore("c-throughput", baseline))
	if want := `{"build_functions":-1,"points":-3,"from":"2026-12-25T22:00:00Z","through":"2026-12-26T05:00:00Z","covers_window":true}`; experimentGradeJSON(t, tied.Added) != want ||
		core.Deref(tied.Runs[2].RunID) != "w4" {
		t.Errorf("a fall, w2 and w4 pushed and graded at one time: added = %s, runs %s; want %s, w4 last by its workflow run",
			experimentGradeJSON(t, tied.Added), experimentGradeJSON(t, tied.Runs), want)
	}
	tiedReversed := measure([]telemetry.ExperimentGradeFact{last, first, rise, listing}, experimentGradesBefore("c-throughput", baseline))
	if experimentGradeJSON(t, tiedReversed) != experimentGradeJSON(t, tied) {
		t.Errorf("the tied rows in reverse order = %s, want %s", experimentGradeJSON(t, tiedReversed), experimentGradeJSON(t, tied))
	}

	noBaseline := measure(rows, experimentGradesBefore("c-throughput"))
	if want := `{"build_functions":-2,"points":-3,"from":"2026-12-26T01:00:00Z","through":"2026-12-26T05:00:00Z","covers_window":false}`; experimentGradeJSON(t, noBaseline.Added) != want ||
		noBaseline.Before != nil || !strings.Contains(core.Deref(noBaseline.Reason), "before is unknown: no graded run in the seven days before the window") {
		t.Errorf("no baseline: added = %s, reason %v; want %s, and before null beside its reason",
			experimentGradeJSON(t, noBaseline.Added), noBaseline.Reason, want)
	}
	for _, tc := range []struct {
		name   string
		before api.ExperimentGradeReadForTest
		reason string
	}{
		{"a refused read of the days before", *api.NewExperimentGradeReadForTest(api.ExperimentGradeReadFieldsForTest{Reason: "the store refuses Dispatch's reader the scoped grade read"}),
			"the store refuses Dispatch's reader the scoped grade read"},
		{"a listing of the days before that is not complete", experimentGradeOne(from.Add(-7*24*time.Hour), from,
			experimentListing("c-throughput", from.Add(-7*24*time.Hour), from, "listing", "the listing is still running"), baseline,
		), "the listing is still running"},
	} {
		got := measure(rows, tc.before)
		if got.Added == nil || got.Added.CoversWindow || got.Before != nil || !strings.Contains(core.Deref(got.Reason), tc.reason) {
			t.Errorf("%s: measure = %s; want added from w1, not covering the window, and before null beside a reason holding %q",
				tc.name, experimentGradeJSON(t, got), tc.reason)
		}
	}
	single := measure([]telemetry.ExperimentGradeFact{listing, first, reopened}, experimentGradesBefore("c-throughput"))
	if single.Added != nil || !strings.Contains(core.Deref(single.Reason), "fewer than two graded runs") {
		t.Errorf("no baseline and one graded run: measure = %s; want added null beside the reason", experimentGradeJSON(t, single))
	}
	none := measure([]telemetry.ExperimentGradeFact{listing, reopened}, experimentGradesBefore("c-throughput", baseline))
	if none.Added != nil || !strings.Contains(core.Deref(none.Reason), "no graded run in the window") || none.Before == nil {
		t.Errorf("no graded run in the window: measure = %s; want added null beside the reason, before kept", experimentGradeJSON(t, none))
	}

	noCollector := experimentGradedRun("c-throughput", "w2", from.Add(5*time.Hour), 9, 6)
	delete(noCollector.Evidence, "collector")
	pointsUnknown := measure([]telemetry.ExperimentGradeFact{listing, first, noCollector}, experimentGradesBefore("c-throughput", baseline))
	if added := pointsUnknown.Added; added == nil || added.Points != nil || added.BuildFunctions == nil || *added.BuildFunctions != 1 ||
		!strings.Contains(core.Deref(pointsUnknown.Reason), "added.points") || strings.Contains(core.Deref(pointsUnknown.Reason), "added.build_functions") {
		t.Errorf("an unknown last points count: measure = %s; want added.points null and named, build_functions +1 and not named",
			experimentGradeJSON(t, pointsUnknown))
	}
	buildFailed := experimentGradedRun("c-throughput", "b1", from.Add(-2*time.Hour), 8, 5)
	buildFailed.Evidence["build"] = "failed"
	buildUnknown := measure(rows, experimentGradesBefore("c-throughput", buildFailed))
	if added := buildUnknown.Added; added == nil || added.BuildFunctions != nil || added.Points == nil || *added.Points != 1 ||
		!strings.Contains(core.Deref(buildUnknown.Reason), "added.build_functions") || strings.Contains(core.Deref(buildUnknown.Reason), "added.points") ||
		core.Deref(buildUnknown.Before.RunID) != "b1" {
		t.Errorf("an unknown first build count: measure = %s; want added.build_functions null and named, points +1 and not named, "+
			"and b1 still the first run", experimentGradeJSON(t, buildUnknown))
	}
}

// TestEachMeasureIsItsOwnItemNeverSummed holds the grades to one item per measure: one commit
// graded under two measures with equal counts gives two items with those counts each, and no
// number adds them up. A run off main, such as a launch's own branch, is kept and counted: the read
// has no branch filter. The run key differs from the experiment ID.
func TestEachMeasureIsItsOwnItemNeverSummed(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	throughput := experimentGradedRun("c-throughput", "r1", from.Add(time.Hour), 12, 7)
	timed := experimentGradedRun("c-time", "r1", from.Add(time.Hour), 12, 7)
	offMain := experimentGradedRun("c-time", "r2", from.Add(2*time.Hour), 14, 9)
	offMain.Branch = new("exp-xb-r1/attempt-2")
	window := experimentGradesWindow(experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, ""), throughput,
		experimentListing("c-time", from, to, api.ExperimentListingCompleteForTest, ""), timed, offMain)
	before := experimentGradeOne(from.Add(-7*24*time.Hour), from,
		append(api.ExperimentGradeReadFactsForTest(experimentGradesBefore("c-throughput")), api.ExperimentGradeReadFactsForTest(experimentGradesBefore("c-time"))...)...)
	grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, window, before, from, to)
	if len(grades.Measures) != 2 || grades.Measures[0].Measure != "c-throughput" || grades.Measures[1].Measure != "c-time" ||
		len(grades.Measures[0].Runs) != 1 || len(grades.Measures[1].Runs) != 2 ||
		core.Deref(grades.Measures[0].Runs[0].Commit) != core.Deref(grades.Measures[1].Runs[0].Commit) ||
		*grades.Measures[0].Runs[0].BuildFunctions != 12 || *grades.Measures[1].Runs[0].BuildFunctions != 12 {
		t.Fatalf("grades = %s; want two measure items, each with the commit's own 12 build functions", experimentGradeJSON(t, grades))
	}
	if kept := grades.Measures[1].Runs[1]; core.Deref(kept.Branch) != "exp-xb-r1/attempt-2" || kept.BuildFunctions == nil {
		t.Errorf("the run off main = %s, want it kept with its counts", experimentGradeJSON(t, kept))
	}
	if added := grades.Measures[1].Added; added == nil || added.BuildFunctions == nil || *added.BuildFunctions != 2 {
		t.Errorf("c-time's added = %s, want 2 build functions, through the run off main", experimentGradeJSON(t, added))
	}
	if experimentTestRunKey == experimentTestID {
		t.Errorf("UNKNOWN: the run key %q equals the experiment ID, so the test cannot tell them apart", experimentTestRunKey)
	}
}

// TestANewlyConflictedGradeLeavesTheOtherMeasures checks ambiguous saved output for a
// current attempt. Its counts and contribution become unknown, while the separate
// measure keeps its grade.
func TestANewlyConflictedGradeLeavesTheOtherMeasures(t *testing.T) {
	t.Parallel()
	const ambiguousAttempt = "the current grading attempt has ambiguous saved output"
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	before := experimentGradeOne(from.Add(-7*24*time.Hour), from, append(
		api.ExperimentGradeReadFactsForTest(experimentGradesBefore("c-throughput", experimentGradedRun("c-throughput", "a0", from.Add(-time.Hour), 10, 5))),
		api.ExperimentGradeReadFactsForTest(experimentGradesBefore("c-time"))...)...)
	read := func(conflicted bool) api.ExperimentGradesReadForTest {
		graded := experimentGradedRun("c-throughput", "a1", from.Add(time.Hour), 12, 7)
		if conflicted {
			graded.State, graded.Reason = new("conflicted"), new(ambiguousAttempt)
			graded.Checked, graded.Totals = nil, nil
		}
		return api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, experimentGradesWindow(
			experimentListing("c-throughput", from, to, api.ExperimentListingCompleteForTest, ""), graded,
			experimentListing("c-time", from, to, api.ExperimentListingCompleteForTest, ""),
			experimentGradedRun("c-time", "b1", from.Add(2*time.Hour), 20, 4),
		), before, from, to)
	}
	graded, conflicted := read(false), read(true)
	if len(graded.Measures) != 2 || len(conflicted.Measures) != 2 ||
		len(graded.Measures[0].Runs) != 1 || len(conflicted.Measures[0].Runs) != 1 {
		t.Fatalf("grades = %s, then %s; want two measure items, c-throughput with one run, before and after the conflict",
			experimentGradeJSON(t, graded), experimentGradeJSON(t, conflicted))
	}
	if graded.Measures[0].Added == nil || graded.Measures[0].Runs[0].BuildFunctions == nil {
		t.Fatalf("control: before the conflict, grades = %s; want a1's counts and an added change", experimentGradeJSON(t, graded))
	}
	if run := conflicted.Measures[0].Runs[0]; core.Deref(run.State) != "conflicted" || run.BuildFunctions != nil || run.Points != nil ||
		run.Totals.Functions != nil || conflicted.Measures[0].Added != nil ||
		!strings.Contains(core.Deref(run.Reason), ambiguousAttempt) {
		t.Errorf("after the conflict, c-throughput = %s; want a1 conflicted with no count beside its reason, and no added change",
			experimentGradeJSON(t, conflicted.Measures[0]))
	}
	if experimentGradeJSON(t, conflicted.Measures[1]) != experimentGradeJSON(t, graded.Measures[1]) {
		t.Errorf("c-time changed with the conflict of another measure: %s, was %s",
			experimentGradeJSON(t, conflicted.Measures[1]), experimentGradeJSON(t, graded.Measures[1]))
	}
}

// experimentGradeOne is a grade read answered in one piece, the whole hours [since, until).
func experimentGradeOne(since, until time.Time, facts ...telemetry.ExperimentGradeFact) api.ExperimentGradeReadForTest {
	return *api.NewExperimentGradeReadForTest(api.ExperimentGradeReadFieldsForTest{Answers: []api.ExperimentGradeAnswerForTest{*api.NewExperimentGradeAnswerForTest(api.ExperimentGradeAnswerFieldsForTest{Since: since, Until: until, Facts: facts})}})
}

// experimentGradePieces is a grade read answered in pieces, the facts of each in the same order.
func experimentGradePieces(pieces []api.ExperimentPieceForTest, facts ...[]telemetry.ExperimentGradeFact) api.ExperimentGradeReadForTest {
	var read api.ExperimentGradeReadForTest
	for index, piece := range pieces {
		(*api.ExperimentGradeReadAnswersForTest(&read)) = append(*api.ExperimentGradeReadAnswersForTest(&read), *api.NewExperimentGradeAnswerForTest(api.ExperimentGradeAnswerFieldsForTest{Since: api.ExperimentPieceSinceForTest(&piece), Until: api.ExperimentPieceUntilForTest(&piece), Facts: facts[index]}))
	}
	return read
}

// TestEachGradeReadIsAskedInCoveringPiecesAndKeptByPushTime holds the two grade reads of a window
// of seven days from 19:09Z, each answered in the two pieces that cover its interval, 168 hours and
// 1 hour. The window keeps the runs pushed at its start and 1 ms before its end, from either piece,
// and leaves out the runs pushed 1 ms before its start and at its end, which the pieces hold. The
// read of the seven days before keeps the run pushed 1 ms before the window as the measure's run
// before, and leaves out a run pushed 1 ms before its own start. A listing answered in both pieces
// is listed once. Each piece needs a listing of the measure that is complete over the part of the
// interval it holds: one that starts at the window's start is enough, and so is a listing of each
// piece over its own part alone, while a piece with no listing, a listing that starts a minute after
// the window's start, and one that ends at the first piece's end each leave the runs unknown. A run
// with no push time is kept from a piece inside the window, and from a piece that reaches outside it
// leaves the runs unknown.
func TestEachGradeReadIsAskedInCoveringPiecesAndKeptByPushTime(t *testing.T) {
	t.Parallel()
	from := experimentDay.Add(19*time.Hour + 9*time.Minute)
	to := from.Add(7 * 24 * time.Hour)
	week := from.Add(-api.ExperimentGradesBeforeDaysForTest * 24 * time.Hour)
	windowPieces, beforePieces := api.ExperimentCoveringPiecesForTest(from, to), api.ExperimentCoveringPiecesForTest(week, from)
	if len(windowPieces) != 2 || len(beforePieces) != 2 {
		t.Fatalf("the window's covering pieces %v and those of the seven days before %v, want two each", windowPieces, beforePieces)
	}
	listing := experimentListing("c-throughput", week.Add(-time.Hour), to.Add(time.Hour), api.ExperimentListingCompleteForTest, "")
	run := func(id string, pushed time.Time, functions float64) telemetry.ExperimentGradeFact {
		return experimentGradedRun("c-throughput", id, pushed, functions, functions/2)
	}
	window := func(first, second telemetry.ExperimentGradeFact) api.ExperimentGradeReadForTest {
		return experimentGradePieces(windowPieces,
			[]telemetry.ExperimentGradeFact{first, run("b1", from.Add(-time.Millisecond), 10), run("w1", from, 12)},
			[]telemetry.ExperimentGradeFact{second, run("w2", to.Add(-time.Millisecond), 15), run("w3", to, 20)})
	}
	before := experimentGradePieces(beforePieces,
		[]telemetry.ExperimentGradeFact{listing, run("b0", week.Add(-time.Millisecond), 30)},
		[]telemetry.ExperimentGradeFact{listing, run("b1", from.Add(-time.Millisecond), 10)})
	runIDs := func(measure api.ExperimentGradeMeasureReadForTest) []string {
		ids := []string{}
		for _, each := range measure.Runs {
			ids = append(ids, core.Deref(each.RunID))
		}
		return ids
	}

	grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, window(listing, listing), before, from, to)
	if len(grades.Measures) != 1 || grades.Reason != nil {
		t.Fatalf("grades = %s, want the one measure c-throughput", experimentGradeJSON(t, grades))
	}
	measure := grades.Measures[0]
	if !slices.Equal(runIDs(measure), []string{"w1", "w2"}) || measure.Before == nil || core.Deref(measure.Before.RunID) != "b1" ||
		len(measure.Coverage) != 1 || measure.Reason != nil || measure.Added == nil || measure.Added.BuildFunctions == nil ||
		*measure.Added.BuildFunctions != 5 || !measure.Added.CoversWindow {
		t.Errorf("c-throughput = %s; want the runs w1 and w2, b1 before, its listing once, and 5 build functions added from b1 to w2",
			experimentGradeJSON(t, measure))
	}
	prior := experimentListing("c-throughput", week, from, api.ExperimentListingCompleteForTest, "")
	prior.ListedAt = new(to.Add(3 * time.Hour))
	future := experimentListing("c-throughput", to, to.Add(time.Hour), api.ExperimentListingCompleteForTest, "")
	future.ListedAt = new(to.Add(4 * time.Hour))
	covering := window(listing, listing)
	(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&covering))[0])) = append(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&covering))[0]), prior)
	(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&covering))[1])) = append(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&covering))[1]), future)
	clipped := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, covering, before, from, to)
	if len(clipped.Measures) != 1 {
		t.Fatalf("grade read with disjoint listings = %s; want the covered measure", experimentGradeJSON(t, clipped))
	}
	got := clipped.Measures[0]
	if !slices.Equal(runIDs(got), []string{"w1", "w2"}) || got.Reason != nil || got.Added == nil ||
		got.Added.BuildFunctions == nil || *got.Added.BuildFunctions != 5 || !got.Added.CoversWindow ||
		len(got.Coverage) != 1 || !api.ExperimentGradesListedAtForTest(clipped).Equal(*listing.ListedAt) {
		t.Errorf("grade read with disjoint listings = %s; want w1 and w2, their signed change, and only the in-window listing", experimentGradeJSON(t, clipped))
	}

	t.Run("one bound proves a newer incomplete listing is disjoint", func(t *testing.T) {
		earlier, later := prior, future
		earlier.CoveredFrom, later.CoveredUntil = nil, nil
		earlier.State, later.State = new("incomplete"), new("incomplete")
		for _, tc := range []struct {
			name string
			row  telemetry.ExperimentGradeFact
		}{{"ends at the window start", earlier}, {"starts at the window end", later}} {
			t.Run(tc.name, func(t *testing.T) {
				reads := window(listing, listing)
				for i := range *api.ExperimentGradeReadAnswersForTest(&reads) {
					(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&reads))[i])) = append(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&reads))[i]), tc.row)
				}
				clipped := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, reads, before, from, to)
				got := clipped.Measures[0]
				if !slices.Equal(runIDs(got), []string{"w1", "w2"}) || got.Reason != nil || got.Added == nil ||
					got.Added.BuildFunctions == nil || *got.Added.BuildFunctions != 5 ||
					len(got.Coverage) != 1 || !api.ExperimentGradesListedAtForTest(clipped).Equal(*listing.ListedAt) {
					t.Errorf("disjoint listing poisoned the grade window: %s", experimentGradeJSON(t, clipped))
				}
			})
		}
	})

	t.Run("one bound leaves overlap possible", func(t *testing.T) {
		overlap := prior
		overlap.CoveredFrom, overlap.CoveredUntil = nil, new(from.Add(time.Millisecond))
		overlap.State, overlap.Reason = new("incomplete"), new("the listing was interrupted")
		reads := window(listing, listing)
		(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&reads))[0])) = append(*api.ExperimentGradeAnswerFactsForTest(&(*api.ExperimentGradeReadAnswersForTest(&reads))[0]), overlap)
		clipped := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, reads, before, from, to)
		got := clipped.Measures[0]
		if got.Runs != nil || got.Added != nil || core.Deref(got.Reason) != "runs and added are unknown: the listing was interrupted" ||
			!api.ExperimentGradesListedAtForTest(clipped).Equal(*overlap.ListedAt) {
			t.Errorf("possibly overlapping listing = %s, want its publication and its unknown reason", experimentGradeJSON(t, clipped))
		}
	})

	uncovered := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, window(prior, future), before, from, to)
	if len(uncovered.Measures) != 1 || uncovered.Measures[0].Runs != nil || uncovered.Measures[0].Added != nil ||
		len(uncovered.Measures[0].Coverage) != 0 || !api.ExperimentGradesListedAtForTest(uncovered).IsZero() {
		t.Errorf("grade read with only disjoint listings = %s; want unknown runs and publication", experimentGradeJSON(t, uncovered))
	}

	onlyEarly := experimentGradePieces(beforePieces,
		[]telemetry.ExperimentGradeFact{listing, run("b0", week.Add(-time.Millisecond), 30)}, []telemetry.ExperimentGradeFact{listing})
	early := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, window(listing, listing), onlyEarly, from, to)
	if measure := early.Measures[0]; measure.Before != nil || !strings.Contains(core.Deref(measure.Reason), "no graded run in the seven days before the window") {
		t.Errorf("with b0 alone, pushed 1 ms before the seven days, c-throughput = %s; want no run before, beside the reason",
			experimentGradeJSON(t, measure))
	}

	fromStart := experimentListing("c-throughput", from, to.Add(time.Hour), api.ExperimentListingCompleteForTest, "")
	late := experimentListing("c-throughput", from.Add(time.Minute), to.Add(time.Hour), api.ExperimentListingCompleteForTest, "")
	short := experimentListing("c-throughput", week.Add(-time.Hour), api.ExperimentPieceUntilForTest(&windowPieces[0]), api.ExperimentListingCompleteForTest, "")
	other := experimentListing("c-time", week.Add(-time.Hour), to.Add(time.Hour), api.ExperimentListingCompleteForTest, "")
	ownFirst := experimentListing("c-throughput", from, api.ExperimentPieceUntilForTest(&windowPieces[0]), api.ExperimentListingCompleteForTest, "")
	ownSecond := experimentListing("c-throughput", api.ExperimentPieceSinceForTest(&windowPieces[1]), to, api.ExperimentListingCompleteForTest, "")
	undated := run("w4", from.Add(time.Hour), 13)
	undated.PushedAt = nil
	for _, tc := range []struct {
		what   string
		window api.ExperimentGradeReadForTest
		reason string
	}{
		{"a listing that starts at the window's start", window(fromStart, fromStart), ""},
		{"a listing of each piece over its own part of the window alone", window(ownFirst, ownSecond), ""},
		{"a second piece with no listing of the measure", window(listing, other), "no listing of the measure's sources covers the period"},
		{"a listing that starts a minute after the window's start", window(late, late),
			"a listing of the measure's sources is not complete over the period"},
		{"a listing that ends at the first piece's end", window(short, short), "a listing of the measure's sources is not complete over the period"},
		{"a run with no push time from a piece that reaches outside the window", experimentGradePieces(windowPieces,
			[]telemetry.ExperimentGradeFact{listing, undated, run("w1", from, 12)}, []telemetry.ExperimentGradeFact{listing}),
			"a run of the measure has no push time, so it cannot be placed in the period"},
	} {
		grades := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, tc.window, before, from, to)
		var measure api.ExperimentGradeMeasureReadForTest
		for _, each := range grades.Measures {
			if each.Measure == "c-throughput" {
				measure = each
			}
		}
		if tc.reason == "" {
			if !slices.Equal(runIDs(measure), []string{"w1", "w2"}) || measure.Reason != nil {
				t.Errorf("%s: c-throughput = %s, want the runs w1 and w2 and no reason", tc.what, experimentGradeJSON(t, measure))
			}
			continue
		}
		if measure.Measure == "" || measure.Runs != nil || measure.Added != nil || !strings.Contains(core.Deref(measure.Reason), tc.reason) {
			t.Errorf("%s: c-throughput = %s, want no runs and no added beside a reason holding %q", tc.what, experimentGradeJSON(t, measure), tc.reason)
		}
	}

	day, dayEnd := experimentDay, experimentDay.Add(24*time.Hour)
	inside := api.ExperimentGradesOfForTest(experimentTestProject, experimentTestID, experimentGradeOne(day, dayEnd,
		experimentListing("c-throughput", day, dayEnd, api.ExperimentListingCompleteForTest, ""), undated, run("d1", day.Add(2*time.Hour), 14)),
		experimentGradesBefore("c-throughput"), day, dayEnd)
	if measure := inside.Measures[0]; !slices.Equal(runIDs(measure), []string{"w4", "d1"}) {
		t.Errorf("a run with no push time from the one piece of a whole-hour day: c-throughput = %s, want it kept first, then d1",
			experimentGradeJSON(t, measure))
	}
}

func TestGradeSourcePublicationRequiresAttributedListingTime(t *testing.T) {
	t.Parallel()
	from, to := experimentDay, experimentDay.Add(24*time.Hour)
	listed := to.Add(time.Hour)
	for _, tc := range []struct {
		name, project, experiment string
		listedAt                  *time.Time
		wantVersion               string
		rejected, refused         bool
	}{
		{name: "dated coverage", project: experimentTestProject, experiment: experimentTestID, listedAt: &listed, wantVersion: "2026-12-27T01:00:00Z"},
		{name: "undated coverage", project: experimentTestProject, experiment: experimentTestID},
		{name: "wrong project", project: "OTHER", experiment: experimentTestID, listedAt: &listed, rejected: true},
		{name: "wrong experiment", project: experimentTestProject, experiment: "exp-xa", listedAt: &listed, rejected: true},
		{name: "refused read", refused: true, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const measure = "c-throughput"
			listing := func(project, experiment string, start, end time.Time, listedAt *time.Time) string {
				var listedMillis *int64
				if listedAt != nil {
					listedMillis = new(listedAt.UnixMilli())
				}
				return experimentGradeJSON(t, map[string]any{
					"kind": "coverage", "project": project, "experiment_id": experiment, "run_key": experimentTestRunKey,
					"measure": measure, "state": "complete", "covered_from": start.UnixMilli(), "covered_until": end.UnixMilli(), "listed_at": listedMillis,
				})
			}
			before := listing(experimentTestProject, experimentTestID, from.Add(-7*24*time.Hour), from, &from)
			window := listing(tc.project, tc.experiment, from, to, tc.listedAt)
			run := experimentGradeJSON(t, map[string]any{
				"kind": "grade", "project": experimentTestProject, "experiment_id": experimentTestID, "run_key": experimentTestRunKey,
				"measure": measure, "state": "graded", "run_id": "w1", "pushed_at": from.Add(time.Hour).UnixMilli(),
				"grade_failed": 0, "checked": map[string]float64{"built.functions": 12}, "evidence": map[string]string{"build": "ok"},
			})
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("param_until") == fmt.Sprint(from.UnixMilli()) {
					_, _ = fmt.Fprintln(w, before)
					return
				}
				if tc.refused {
					w.Header().Set("X-ClickHouse-Exception-Code", "497")
					http.Error(w, "read refused", http.StatusForbidden)
					return
				}
				_, _ = fmt.Fprintln(w, window)
				_, _ = fmt.Fprintln(w, run)
			}))
			t.Cleanup(store.Close)
			s := api.ServerForTest{Server: &core.Server{Telemetry: telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetry.Login{User: "reader"}})}}
			grades, source := api.ServerExperimentGradesReadForTest(&s, t.Context(), experimentTestProject, experimentTestID, from, to)

			if tc.wantVersion == "" {
				if source.PublishedAt != nil || source.Version != nil {
					t.Errorf("publication = %s, want null published_at and version", experimentGradeJSON(t, source))
				}
				if core.Deref(source.Reason) == "" {
					t.Errorf("source = %s, want a reason for the unknown publication age", experimentGradeJSON(t, source))
				}
			} else if source.PublishedAt == nil || !source.PublishedAt.Equal(listed) ||
				core.Deref(source.Version) != tc.wantVersion || source.Reason != nil {
				t.Errorf("source = %s, want publication at %s with no reason", experimentGradeJSON(t, source), tc.wantVersion)
			}
			if tc.rejected {
				if len(grades.Measures) != 0 || core.Deref(grades.Reason) == "" || core.Deref(source.Reason) != core.Deref(grades.Reason) {
					t.Errorf("grades = %s, source = %s, want no measure and the same reason on both",
						experimentGradeJSON(t, grades), experimentGradeJSON(t, source))
				}
				return
			}
			if len(grades.Measures) != 1 || grades.Reason != nil {
				t.Fatalf("grades = %s, want one measure and no source-wide grade reason", experimentGradeJSON(t, grades))
			}
			got := grades.Measures[0]
			if len(got.Coverage) != 1 || (got.Coverage[0].ListedAt == nil) != (tc.listedAt == nil) ||
				len(got.Runs) != 1 || got.Runs[0].BuildFunctions == nil || *got.Runs[0].BuildFunctions != 12 {
				t.Errorf("measure = %s, want the coverage and the run's 12 built functions", experimentGradeJSON(t, got))
			}
		})
	}
}
