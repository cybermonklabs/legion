package main

import (
	"math"
	"sync"
	"testing"
	"time"
)

// testStart is the start of the traffic of every generated world the tests read.
var testStart = time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

var (
	fullWorldOnce sync.Once
	fullWorld     *World
	fullWorldErr  error
)

// runWorld is the world of the provisional run, 1x for an hour, 10x for three, 1x for two, from
// the busiest hour's shapes: what the run sends and withholds.
func runWorld(t *testing.T) *World {
	t.Helper()
	fullWorldOnce.Do(func() {
		shapes, err := loadShapes()
		if err != nil {
			fullWorldErr = err
			return
		}
		fullWorld = Generate(shapes, DefaultConfig(1, testStart))
	})
	if fullWorldErr != nil {
		t.Fatal(fullWorldErr)
	}
	return fullWorld
}

// within fails the test where k of n is further than four standard deviations (and one) from the
// share p, naming what it counted.
func within(t *testing.T, what string, k, n int, p float64) {
	t.Helper()
	if n == 0 {
		t.Errorf("%s: nothing counted, so no share can be read", what)
		return
	}
	mean := float64(n) * p
	tolerance := 4*math.Sqrt(mean*(1-p)) + 1
	if math.Abs(float64(k)-mean) > tolerance {
		t.Errorf("%s: %d of %d (%.4f%%), want about %.4f%% (%.1f ± %.1f)", what, k, n, 100*float64(k)/float64(n), 100*p, mean, tolerance)
	}
}

// Each kind of withheld delivery the brief names is withheld at its share, and each is recorded
// with its reason: (a) 0.1 % of check_run created, of check_run completed and of check_suite
// completed; (b) 0.05 % of suites lose their check_suite and workflow_run completions together; (c)
// 0.05 % of heads lose every delivery after their first check run's creation; (d) 10 % of re-runs
// lose attempt 2's workflow_run completed and another 10 % attempt 2's check_suite completed; (e)
// 0.1 % of workflow_run completions are lost while their suite's completion is delivered, and
// 0.05 % of merge-group and default-branch push heads lose every delivery after their first check
// run's creation.
func TestEachWithheldKindIsWithheldAtItsShare(t *testing.T) {
	w := runWorld(t)
	type count struct{ withheld, all int }
	counts := map[string]*count{}
	add := func(key string, withheld bool) {
		c := counts[key]
		if c == nil {
			c = &count{}
			counts[key] = c
		}
		c.all++
		if withheld {
			c.withheld++
		}
	}
	for _, d := range w.Deliveries {
		if d.Head.Quiet != "" && d.At.After(d.Head.Cut) || d.Withheld == ReasonB || d.Withheld == ReasonD {
			continue
		}
		switch {
		case d.Kind == KindCheckRun && d.Action == "created":
			add("a created", d.Withheld == ReasonA)
		case d.Kind == KindCheckRun && d.Action == "completed":
			add("a completed", d.Withheld == ReasonA)
		case d.Kind == KindCheckSuite && d.Action == "completed":
			add("a suite", d.Withheld == ReasonA)
		case d.Kind == KindWorkflowRun && d.Action == "completed":
			if d.Withheld == ReasonE && w.delivered(d.Run, d.Attempt, KindCheckSuite, "completed") {
				add("e", true)
			} else if d.Withheld == "" {
				add("e", false)
			}
		}
	}
	within(t, "(a) check_run created withheld", counts["a created"].withheld, counts["a created"].all, 0.001)
	within(t, "(a) check_run completed withheld", counts["a completed"].withheld, counts["a completed"].all, 0.001)
	within(t, "(a) check_suite completed withheld", counts["a suite"].withheld, counts["a suite"].all, 0.001)
	within(t, "(e) workflow_run completed withheld with its suite's completion delivered", counts["e"].withheld, counts["e"].all, 0.001)

	suites, lostTogether := 0, 0
	reruns, loseRun, loseSuite := 0, 0, 0
	for _, run := range w.Runs {
		suites++
		if run.LostTogether {
			lostTogether++
			if w.delivered(run, 1, KindCheckSuite, "completed") || w.delivered(run, 1, KindWorkflowRun, "completed") {
				t.Errorf("run %d lost its completions together (b), yet one of them is delivered", run.ID)
			}
		}
		if run.ReRun == nil {
			continue
		}
		reruns++
		switch run.ReRun.Lose {
		case KindWorkflowRun:
			loseRun++
			if w.delivered(run, 2, KindWorkflowRun, "completed") {
				t.Errorf("run %d's attempt 2 should have lost its workflow_run completed (d), yet it is delivered", run.ID)
			}
		case KindCheckSuite:
			loseSuite++
			if w.delivered(run, 2, KindCheckSuite, "completed") {
				t.Errorf("run %d's attempt 2 should have lost its check_suite completed (d), yet it is delivered", run.ID)
			}
		}
	}
	within(t, "(b) suites losing check_suite and workflow_run completed together", lostTogether, suites, 0.0005)
	within(t, "(d) re-runs losing attempt 2's workflow_run completed", loseRun, reruns, 0.1)
	within(t, "(d) re-runs losing attempt 2's check_suite completed", loseSuite, reruns, 0.1)

	heads, quietC, groupHeads, quietE := 0, 0, 0, 0
	for _, h := range w.Heads {
		heads++
		if h.Quiet == ReasonC {
			quietC++
		}
		if h.Kind == HeadMergeGroup || h.Kind == HeadPush {
			groupHeads++
			if h.Quiet == ReasonE {
				quietE++
			}
		}
	}
	within(t, "(c) heads losing every delivery after their first check run's creation", quietC, heads, 0.0005)
	within(t, "(e) merge-group and push heads losing every delivery after their first check run's creation", quietE, groupHeads, 0.0005)
	if quietC == 0 || quietE == 0 || lostTogether == 0 || loseRun == 0 || loseSuite == 0 {
		t.Errorf("the run withholds none of a kind: (c) %d heads, (e) %d heads, (b) %d suites, (d) %d and %d re-runs", quietC, quietE, lostTogether, loseRun, loseSuite)
	}
}

// At a quiet head, the first check run's created delivery and every delivery before it go out, and
// every delivery after it is withheld, recorded under the head's reason.
func TestAQuietHeadKeepsOnlyWhatCameBeforeItsFirstCheckRun(t *testing.T) {
	w := runWorld(t)
	seen := 0
	for _, h := range w.Heads {
		if h.Quiet == "" {
			continue
		}
		seen++
		firstCreated := false
		for _, d := range w.Deliveries {
			if d.Head != h {
				continue
			}
			after := d.At.After(h.Cut)
			if after && d.Withheld != h.Quiet {
				t.Errorf("head %s (%s): %s %s at %s, after the cut at %s, is withheld as %q", h.SHA, h.Quiet, d.Kind, d.Action, d.At, h.Cut, d.Withheld)
			}
			if !after && d.Withheld == h.Quiet {
				t.Errorf("head %s (%s): %s %s at %s, before the cut, is withheld", h.SHA, h.Quiet, d.Kind, d.Action, d.At)
			}
			if d.At.Equal(h.Cut) && d.Kind == KindCheckRun && d.Action == "created" && d.Withheld == "" {
				firstCreated = true
			}
		}
		if !firstCreated {
			t.Errorf("head %s (%s): its first check run's created delivery is not the delivered cut", h.SHA, h.Quiet)
		}
	}
	if seen == 0 {
		t.Fatal("the run has no quiet head, so nothing was checked")
	}
}

// 5 % of workflow runs get a second attempt, half of them partial; workflow_job deliveries are fed
// for half of the re-runs; one re-run in five has one job fewer in attempt 2. A partial re-run's
// carried-over runs are new check runs holding attempt 1's times and conclusion, and attempt 2's
// suite completion counts attempt 2's runs.
func TestReRunsHaveTheBriefsShapes(t *testing.T) {
	w := runWorld(t)
	couldBeFewer := 0
	runs, reruns, partial, fed, fewer := 0, 0, 0, 0, 0
	for _, run := range w.Runs {
		runs++
		if run.ReRun == nil {
			if len(run.Attempts) != 1 {
				t.Errorf("run %d is no re-run yet has %d attempts", run.ID, len(run.Attempts))
			}
			continue
		}
		reruns++
		first, second := run.Attempts[0], run.Attempts[1]
		if run.ReRun.Partial {
			partial++
		}
		if run.ReRun.Fed {
			fed++
		}
		if len(first.Jobs) > 1 {
			couldBeFewer++
		}
		want := len(first.Jobs)
		if run.ReRun.OneFewer {
			fewer++
			want--
		}
		if len(second.Jobs) != want {
			t.Errorf("run %d: attempt 2 holds %d runs, want %d (attempt 1 holds %d, one fewer %t)", run.ID, len(second.Jobs), want, len(first.Jobs), run.ReRun.OneFewer)
		}
		if !second.Start.After(first.End) {
			t.Errorf("run %d: attempt 2 starts at %s, not after attempt 1 ends at %s", run.ID, second.Start, first.End)
		}
		carried := 0
		for i, job := range second.Jobs {
			if job.ID == first.Jobs[i].ID {
				t.Errorf("run %d: attempt 2's run %d keeps attempt 1's id", run.ID, job.ID)
			}
			if job.CarriedFrom == nil {
				continue
			}
			carried++
			if !job.StartedField.Equal(job.CarriedFrom.StartedField) || !job.CompletedField.Equal(job.CarriedFrom.CompletedField) || job.Conclusion != job.CarriedFrom.Conclusion {
				t.Errorf("run %d: carried-over run %d does not hold attempt 1's times and conclusion", run.ID, job.ID)
			}
		}
		if !run.ReRun.Partial && carried != 0 {
			t.Errorf("run %d: a full re-run carries %d runs over", run.ID, carried)
		}
		if run.ReRun.Partial && carried == len(second.Jobs) {
			t.Errorf("run %d: a partial re-run runs none of its jobs again", run.ID)
		}
		jobs := 0
		for _, d := range w.Deliveries {
			if d.Run == run && d.Attempt == 2 && d.Kind == KindWorkflowJob {
				jobs++
			}
		}
		if run.ReRun.Fed != (jobs > 0) {
			t.Errorf("run %d: fed %t, yet attempt 2 sends %d workflow_job deliveries", run.ID, run.ReRun.Fed, jobs)
		}
		if got := w.SuiteAt(run.Suite, second.SuiteDoneAt).LatestCount; got != len(second.Jobs) {
			t.Errorf("run %d: attempt 2's completed suite counts %d runs, want %d", run.ID, got, len(second.Jobs))
		}
	}
	within(t, "workflow runs re-run", reruns, runs, 0.05)
	within(t, "re-runs that are partial", partial, reruns, 0.5)
	within(t, "re-runs fed workflow_job deliveries", fed, reruns, 0.5)
	// A re-run of a one-job attempt cannot run one job fewer, so the share is of the re-runs that
	// could: the busiest hour's heads hold many one-job runs.
	within(t, "re-runs that could run one job fewer and did", fewer, couldBeFewer, 0.2)
}

// The run sends each CI kind at the rates file's 1x hour times each phase's scale, counting
// withheld deliveries too: each phase's heads arrive at its rate within 5 %, and the deliveries of
// all of them come to the rates file's counts within 10 % (workflow_job within 15 %:
// rates-e1-intake.json splits its actions by mix-w1b's weights, which the simulator does not copy).
//
// A delivery is counted in the phase its head started in, not the phase its own moment falls in: a
// head's jobs run for minutes and sometimes hours, so its deliveries spill into the phases after
// it, and a wall-clock window would read the spill rather than the rate. The deliveries are not
// read per phase either: the busiest hour's heads hold 1 to 191 runs, and over a 1x phase's ~1,100
// heads that spread swings the run-level counts by about 30 % (measured: 19,335 workflow_run
// deliveries against 14,877 in one run's 1x hour). The 10x phase's 33,000 heads hold it to 2 %, and
// the whole run's 37,000 heads to 1 %.
func TestTheRunSendsTheRatesFilesHourScaledPerPhase(t *testing.T) {
	w := runWorld(t)
	perHour := map[string]float64{KindWorkflowJob: 134395, KindCheckRun: 121212, KindWorkflowRun: 14877, KindCheckSuite: 6042}
	tolerance := map[string]float64{KindWorkflowJob: 0.15, KindCheckRun: 0.10, KindWorkflowRun: 0.10, KindCheckSuite: 0.10}
	heads := map[string]int{}
	for _, h := range w.Heads {
		heads[w.Config.PhaseAt(h.At)]++
	}
	scaledHours := 0.0
	for _, phase := range w.Config.Phases {
		scaledHours += phase.Scale * phase.Duration.Hours()
	}
	headsPerScaledHour := float64(len(w.Heads)) / scaledHours
	for _, phase := range w.Config.Phases {
		want := headsPerScaledHour * phase.Scale * phase.Duration.Hours()
		if got := float64(heads[phase.Name]); math.Abs(got-want) > 0.05*want {
			t.Errorf("%s: %d heads, want %.0f within 5%% (the run's %d heads over %.0f scaled hours)",
				phase.Name, heads[phase.Name], want, len(w.Heads), scaledHours)
		}
	}
	counts := map[string]int{}
	for _, d := range w.Deliveries {
		if w.Config.PhaseAt(d.Head.At) != "" {
			counts[d.Kind]++
		}
	}
	for kind, rate := range perHour {
		want := rate * scaledHours
		if got := float64(counts[kind]); math.Abs(got-want) > tolerance[kind]*want {
			t.Errorf("the run: %s %d deliveries, want %.0f within %.0f%%", kind, counts[kind], want, 100*tolerance[kind])
		}
	}
}

// A run's skew between a related pair (each check run's completion after its job's and after its
// suite's completion) is exponential with a p99 of 2 minutes: about 1 % of the check runs complete
// more than 2 minutes after their job.
func TestTheSkewIsExponentialWithAP99OfTwoMinutes(t *testing.T) {
	w := runWorld(t)
	n, late := 0, 0
	for _, run := range w.Runs {
		for _, attempt := range run.Attempts {
			for _, job := range attempt.Jobs {
				n++
				if job.Skew > 2*time.Minute {
					late++
				}
			}
		}
	}
	within(t, "check runs whose completion lands more than 2 minutes after their job's", late, n, 0.01)
}
