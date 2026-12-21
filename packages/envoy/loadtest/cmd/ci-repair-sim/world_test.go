package main

import (
	"encoding/json"
	"fmt"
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

// stepZeroBPairs are the world's pairs of related deliveries Step 0b pairs in production (plan §6
// Step 0b), each read from the deliveries alone: a job's workflow_job completed (A) and its
// check_run completed (B); a suite's check_suite completed (A) and the attempt's check_run completed
// that arrives last (B); an attempt's workflow_run completed (A) and its suite's check_suite
// completed (B). Each skew is B's arrival less A's. afterSuite and afterRun hold, for each
// check_run completed, how long after its suite's and after its workflow run's completion it arrives.
type stepZeroBPairs struct {
	job, suite, run []time.Duration
	afterSuite      []time.Duration
	afterRun        []time.Duration
}

var (
	pairsOnce  sync.Once
	pairsWorld stepZeroBPairs
)

func pairsOf(t *testing.T) stepZeroBPairs {
	t.Helper()
	w := runWorld(t)
	pairsOnce.Do(func() {
		type attempt struct {
			run int64
			n   int
		}
		suites, runs, last := map[attempt]*Delivery{}, map[attempt]*Delivery{}, map[attempt]*Delivery{}
		checks, jobs := map[*CheckRun]*Delivery{}, map[*CheckRun]*Delivery{}
		for _, d := range w.Deliveries {
			if d.Action != "completed" {
				continue
			}
			k := attempt{d.Run.ID, d.Attempt}
			switch d.Kind {
			case KindCheckSuite:
				suites[k] = d
			case KindWorkflowRun:
				runs[k] = d
			case KindCheckRun:
				checks[d.Job] = d
				if l := last[k]; l == nil || d.At.After(l.At) {
					last[k] = d
				}
			case KindWorkflowJob:
				jobs[d.Job] = d
			}
		}
		var p stepZeroBPairs
		for job, wj := range jobs {
			p.job = append(p.job, checks[job].At.Sub(wj.At))
		}
		for k, cs := range suites {
			p.suite = append(p.suite, last[k].At.Sub(cs.At))
			p.run = append(p.run, cs.At.Sub(runs[k].At))
		}
		for job, cr := range checks {
			k := attempt{job.Attempt.Run.ID, job.Attempt.N}
			p.afterSuite = append(p.afterSuite, cr.At.Sub(suites[k].At))
			p.afterRun = append(p.afterRun, cr.At.Sub(runs[k].At))
		}
		pairsWorld = p
	})
	return pairsWorld
}

// Before Step 0b measures production, plan §6 Step 6 ("Durations and skew") varies related
// deliveries' skew from zero to two minutes in both arrival orders. For each of Step 0b's three
// pairs, the seeded world's skews are never more than 2 minutes, either delivery arrives first about
// half the time, and the skews spread evenly over the range: each 30-second quarter of it holds
// about a quarter of them.
func TestEachStepZeroBPairArrivesUpToTwoMinutesApartInEitherOrder(t *testing.T) {
	p := pairsOf(t)
	for _, pair := range []struct {
		name  string
		skews []time.Duration
	}{
		{"a job's workflow_job completed and its check_run completed", p.job},
		{"a suite's check_suite completed and its last check_run completed", p.suite},
		{"a workflow run's workflow_run completed and its suite's check_suite completed", p.run},
	} {
		bFirst, beyond := 0, 0
		quarters := [4]int{}
		for _, s := range pair.skews {
			if s < 0 {
				bFirst++
				s = -s
			}
			if s > 2*time.Minute {
				beyond++
				continue
			}
			quarters[min(int(s/(30*time.Second)), 3)]++
		}
		if beyond > 0 {
			t.Errorf("%s: %d of %d pairs arrive more than 2 minutes apart", pair.name, beyond, len(pair.skews))
		}
		within(t, pair.name+": the second named arrives first", bFirst, len(pair.skews), 0.5)
		for q, k := range quarters {
			within(t, fmt.Sprintf("%s: skews from %ds to %ds", pair.name, 30*q, 30*(q+1)), k, len(pair.skews), 0.25)
		}
	}
}

// Need 1 reads a run still open G after its suite's or its workflow run's completion was stored,
// and G covers the skew (plan §6 Step 0b: G is at least 2 minutes and the skew's p99). So no check
// run's completion arrives more than 2 minutes after either completion: a draw that let one land
// later would charge the repair with reads the draw made.
func TestNoCheckRunArrivesMoreThanTwoMinutesAfterACompletionThatProvesIt(t *testing.T) {
	p := pairsOf(t)
	for _, proof := range []struct {
		name string
		late []time.Duration
	}{
		{"its suite's check_suite completed", p.afterSuite},
		{"its workflow run's workflow_run completed", p.afterRun},
	} {
		beyond, worst := 0, time.Duration(0)
		for _, l := range proof.late {
			if l > 2*time.Minute {
				beyond++
				worst = max(worst, l)
			}
		}
		if len(proof.late) == 0 {
			t.Errorf("after %s: no check_run completed was read", proof.name)
		}
		if beyond > 0 {
			t.Errorf("%d of %d check_run completions arrive more than 2 minutes after %s, the latest %s after", beyond, len(proof.late), proof.name, worst)
		}
	}
}

// No delivery arrives before the moment its body describes, and a delivery that arrives late still
// describes that moment: an attempt 1 suite completion that arrives after attempt 2 started says
// attempt 1's completion, not attempt 2's state.
func TestADeliveryArrivesNoEarlierThanTheMomentItDescribes(t *testing.T) {
	w := runWorld(t)
	early := 0
	var lateSuite []*Delivery
	for _, d := range w.Deliveries {
		if d.At.Before(d.EventAt()) {
			early++
		}
		if d.Kind == KindCheckSuite && d.Action == "completed" && d.Attempt == 1 && len(d.Run.Attempts) > 1 && !d.At.Before(d.Run.Attempts[1].Start) {
			lateSuite = append(lateSuite, d)
		}
	}
	if early > 0 {
		t.Errorf("%d deliveries arrive before the moment their bodies describe", early)
	}
	if len(lateSuite) == 0 {
		t.Fatal("no attempt 1 suite completion arrives after its attempt 2 started, so none was checked")
	}
	bodies, err := BodiesOf(w)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range lateSuite {
		b, err := bodies.Webhook(d)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			CheckSuite struct {
				Status    string `json:"status"`
				UpdatedAt string `json:"updated_at"`
				Count     int    `json:"latest_check_runs_count"`
			} `json:"check_suite"`
		}
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		first := d.Run.Attempts[0]
		if s := body.CheckSuite; s.Status != "completed" || s.UpdatedAt != stamp(first.SuiteDoneAt) || s.Count != len(first.Jobs) {
			t.Errorf("suite %d's attempt 1 completion, delivered at %s after attempt 2 started at %s, says %+v, want completed at %s with %d runs",
				d.Run.Suite.ID, d.At, d.Run.Attempts[1].Start, s, stamp(first.SuiteDoneAt), len(first.Jobs))
		}
	}
}

// world.json holds the skew the run drew: the largest it allows, and for each of Step 0b's pairs
// its count, how many arrived with the second named first, and the skew's p50, p99 and largest, as
// the deliveries themselves give them.
func TestWorldJSONHoldsEachPairsDrawnSkew(t *testing.T) {
	p := pairsOf(t)
	b, err := json.Marshal(summarize(runWorld(t)))
	if err != nil {
		t.Fatal(err)
	}
	var world struct {
		Skew struct {
			MaxSeconds float64
			Pairs      []struct {
				A, B                               string
				Pairs, BFirst                      int
				P50Seconds, P99Seconds, MaxSeconds float64
			}
		}
	}
	if err := json.Unmarshal(b, &world); err != nil {
		t.Fatal(err)
	}
	if world.Skew.MaxSeconds != 120 {
		t.Errorf("world.json's largest skew is %g s, want 120", world.Skew.MaxSeconds)
	}
	want := []struct {
		a, b  string
		skews []time.Duration
	}{
		{"workflow_job completed", "check_run completed", p.job},
		{"check_suite completed", "last check_run completed", p.suite},
		{"workflow_run completed", "check_suite completed", p.run},
	}
	if len(world.Skew.Pairs) != len(want) {
		t.Fatalf("world.json holds %d pairs, want %d: %+v", len(world.Skew.Pairs), len(want), world.Skew.Pairs)
	}
	for i, w := range want {
		got := world.Skew.Pairs[i]
		bFirst, largest := 0, time.Duration(0)
		for _, s := range w.skews {
			if s < 0 {
				bFirst++
			}
			largest = max(largest, max(s, -s))
		}
		if got.A != w.a || got.B != w.b || got.Pairs != len(w.skews) || got.BFirst != bFirst || got.MaxSeconds != largest.Seconds() {
			t.Errorf("world.json's pair %d is %+v, want %s and %s, %d pairs, %d with the second first, largest %g s",
				i, got, w.a, w.b, len(w.skews), bFirst, largest.Seconds())
		}
		if got.P50Seconds <= 0 || got.P50Seconds > got.P99Seconds || got.P99Seconds > got.MaxSeconds {
			t.Errorf("world.json's pair %d has p50 %g s, p99 %g s, largest %g s: not in order", i, got.P50Seconds, got.P99Seconds, got.MaxSeconds)
		}
	}
}
