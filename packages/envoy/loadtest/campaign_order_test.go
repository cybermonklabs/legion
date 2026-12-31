package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testShapeJobs(tc *testCampaign, keep func(*campaignJob) bool) []string {
	var out []string
	for _, j := range tc.stateNow().Jobs {
		if j.Role == campaignRoleShape && keep(j) {
			out = append(out, j.Shape+"/"+string(j.Kind))
		}
	}
	return out
}

// Each case's first shape to be judged fails while the others' runs are under way.
func TestCampaignDecidesNoCaseBeforeEachOfItsShapesIsJudged(t *testing.T) {
	t.Parallel()
	outcomes := map[string][]string{"prod-32/first": {"fail"}, "n4-48/first": {"fail"}}
	for _, name := range []string{"large-48", "shared-64", "alone-32", "n4-48-inrow", "ep-32-cache"} {
		outcomes[name+"/first"] = []string{"measures-late"}
	}
	tc := newTestCampaign(t, outcomes)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if ladder := testShapeJobs(tc, func(j *campaignJob) bool { return j.Kind == shapeKindLadder }); len(ladder) != 0 {
		t.Errorf("the campaign ran %v while the case's other shapes were under way and passed", ladder)
	}
	if o := tc.stateNow().Outcome; o == nil || o.Named == "" {
		t.Errorf("the campaign ended with %+v, want a named shape", o)
	}
}

func TestCampaignGivesALadderTierThatPassesItsSecondRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"fail"}, "large-48/first": {"fail"}, "shared-64/first": {"fail"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if runs := testShapeJobs(tc, func(j *campaignJob) bool { return j.Shape == "shared-96" && !j.Kind.control() }); !slices.Equal(runs, []string{"shared-96/ladder", "shared-96/second"}) {
		t.Errorf("shared-96 ran %v, want its ladder run and its second run", runs)
	}
}

func TestCampaignRunsTheFirstShapeAloneUntilItsWord(t *testing.T) {
	t.Parallel()
	const word = "dispatch://example/comment/first-passed"
	tc := newTestCampaign(t, nil)
	made := func(j *campaignJob) bool { return j.State != jobQueued }
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "prod-32")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-first-passed") {
		t.Fatalf("the campaign ended with %v, want a wait for -first-passed; it printed:\n%s", err, &tc.out)
	}
	if runs := testShapeJobs(tc, made); !slices.Equal(runs, []string{"prod-32/first"}) {
		t.Errorf("before the word the campaign made %v, want prod-32's first run alone", runs)
	}
	if i := slices.IndexFunc(tc.stateNow().Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDerive }); i >= 0 {
		t.Error("before the word the campaign moved a copy")
	}
	if len(tc.cluster.yields) != 0 {
		t.Errorf("the campaign cut the steps %v of the run that goes alone, for runs that wait for its word", tc.cluster.yields)
	}
	if err := tc.run("-state", tc.state, "-resume"); !errors.As(err, &exit) || exit.status != campaignExitWaits || len(testShapeJobs(tc, made)) != 1 {
		t.Errorf("taken up without the word the campaign ended with %v and made %v, want it to wait still", err, testShapeJobs(tc, made))
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", word); err != nil || len(testShapeJobs(tc, made)) < 2 {
		t.Fatalf("with the word the campaign ended with %v and made %v; it printed:\n%s", err, testShapeJobs(tc, made), &tc.out)
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", word+"-other"); err == nil || !strings.Contains(err.Error(), "-first-passed") {
		t.Errorf("a second word ended with %v, want its refusal", err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", word); err != nil || tc.stateNow().FirstPassed != word {
		t.Errorf("the same word, given again to the campaign that had taken it, ended with %v, want it taken as said", err)
	}
}

func TestCampaignRunsAFirstPairUntilItsWord(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	made := func(j *campaignJob) bool { return j.State != jobQueued }
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "prod-32,large-48")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-first-passed") {
		t.Fatalf("the campaign ended with %v, want a wait for -first-passed; it printed:\n%s", err, &tc.out)
	}
	runs := testShapeJobs(tc, made)
	slices.Sort(runs)
	if !slices.Equal(runs, []string{"large-48/first", "prod-32/first"}) {
		t.Errorf("before the word the campaign made %v, want the first runs of the pair alone", runs)
	}
	unknown := newTestCampaign(t, nil)
	if err := unknown.run(append(slices.Clone(unknown.start), "-first-alone", "prod-32,no-shape")...); err == nil || !strings.Contains(err.Error(), "no-shape") {
		t.Errorf("a pair with an unknown shape ended with %v, want its refusal by name", err)
	}
}

func TestCampaignLeavesANamedRunsInstance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		outcome map[string][]string
		left    bool
	}{{nil, true}, {map[string][]string{"shared-64/first": {"pod-dies"}}, false}} {
		tc := newTestCampaign(t, c.outcome)
		if err := tc.run(append(testDryRunStart(tc.start), "-leave-instance", "shared-64")...); err != nil {
			t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
		}
		jobs := tc.stateNow().Jobs
		i := slices.IndexFunc(jobs, func(j *campaignJob) bool { return j.Shape == "shared-64" && j.Kind == shapeKindFirst })
		if i < 0 || !slices.Contains(jobs[i].Args, "--keep-instance") {
			t.Fatalf("shared-64's first run was not started with --keep-instance: %+v", jobs)
		}
		deleted := slices.ContainsFunc(jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == jobs[i].Name })
		if deleted == c.left {
			t.Errorf("with the outcome %v the campaign deleted the instance that it was to leave: %t, want %t", c.outcome, deleted, !c.left)
		}
	}
	tc := newTestCampaign(t, nil)
	if err := tc.run(append(testDryRunStart(tc.start), "-leave-instance", "no-shape")...); err == nil || !strings.Contains(err.Error(), "no-shape") {
		t.Errorf("-leave-instance of an unknown shape ended with %v, want its refusal by name", err)
	}
}

func TestCampaignJudgesARunOnceItsJudgesInputIsFetched(t *testing.T) {
	t.Parallel()
	for _, late := range []string{"input-after-mark", "copy-after-mark", "copy-at-end"} {
		t.Run(late, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{"prod-32/first": {late}})
			start := testDryRunStart(tc.start)
			if late == "copy-at-end" {
				start = tc.start
			}
			if err := tc.run(start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			waited, judged := false, false
			for _, dir := range tc.stateNow().Reports {
				sum, _, err := readStepFile[shapesSummary](filepath.Join(dir, shapesReportFile), "report", "a shapes report", false)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range sum.Shapes {
					if s.Name != "prod-32" || len(s.Runs) == 0 {
						continue
					}
					r := s.Runs[0]
					judged = strings.Contains(r.WindowFrom, "copy.json's ready_at")
					waits := late == "copy-at-end" && strings.Contains(r.Pending, "copy.json")
					waited = waited || waits
					if r.Void || !judged && !waits {
						t.Errorf("%s: prod-32's run is void %q, pending %q, its start judged from %q; want it judged once its copy.json was read", dir, r.VoidReasons, r.Pending, r.WindowFrom)
					}
				}
			}
			if !judged || waited != (late == "copy-at-end") {
				t.Errorf("prod-32's run waited for its copy.json: %t, and the last report judged it by that file: %t", waited, judged)
			}
		})
	}
}

func TestCampaignFirstGateDecisionTable(t *testing.T) {
	t.Parallel()
	now := testCampaignSnapshot.Add(6 * time.Hour)
	missed := false
	for _, test := range []struct {
		name, kind, verdict, word    string
		cutoff, review               time.Duration
		recall                       *campaignCopyRecall
		dead, blocked, manual, holds bool
	}{
		{name: "pending before cutoff", kind: "review", cutoff: time.Hour, holds: true},
		{name: "pass releases before cutoff", kind: "review", verdict: "pass", cutoff: time.Hour},
		{name: "failed window waits for cutoff", kind: "review", verdict: "fail", cutoff: time.Hour, holds: true},
		{name: "failed window releases at cutoff", kind: "review", verdict: "fail"},
		{name: "missing verdict releases at cutoff", kind: "review"},
		{name: "void window releases immediately", kind: "review", verdict: "unusable", cutoff: time.Hour},
		{name: "failed Job releases immediately", kind: "review", verdict: "unusable", cutoff: time.Hour},
		{name: "missing files release immediately", kind: "review", verdict: "unusable", cutoff: time.Hour},
		{name: "word releases early", kind: "review", word: "dispatch://example/comment/go", cutoff: time.Hour},
		{name: "repair pause before its review", kind: "pause", cutoff: -time.Hour, review: time.Hour, holds: true},
		{name: "repair review releases fitting run", kind: "pause", cutoff: -time.Hour},
		{name: "repair review holds unfit run", kind: "released", blocked: true, holds: true},
		{name: "common defect before review", kind: "defect", review: time.Hour, holds: true},
		{name: "common defect review releases nothing", kind: "defect", review: -time.Hour, holds: true},
		{name: "word ends common defect", kind: "defect", word: "dispatch://example/comment/fixed"},
		{name: "recall running does not hold cutoff", kind: "review", recall: &campaignCopyRecall{}},
		{name: "no proof awaiting ruling does not hold cutoff", kind: "review", recall: &campaignCopyRecall{Held: shapeRecallControlNeverFalls}},
		{name: "recall missed never releases", kind: "review", word: "dispatch://example/comment/go", recall: &campaignCopyRecall{Passed: &missed}, holds: true},
		{name: "no proof ruled not pass never releases", kind: "review", recall: &campaignCopyRecall{Passed: &missed, DecidedBy: "dispatch://example/comment/miss"}, holds: true},
		{name: "dead copy leaves late handling to makeRun", kind: "review", dead: true},
		{name: "released gate never bypasses a missed recall", kind: "released", recall: &campaignCopyRecall{Passed: &missed}, holds: true},
		{name: "no automatic flag keeps manual hold", kind: "review", verdict: "pass", manual: true, holds: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			blocked := []string{}
			if test.blocked {
				blocked = append(blocked, "alone-32")
			}
			dead := ""
			if test.dead {
				dead = "the prepared copy is void"
			}
			b, err := json.Marshal(map[string]any{
				"config":       map[string]any{"first_alone": "n4-48", "first_auto": !test.manual},
				"first_passed": test.word,
				"first_gate": map[string]any{"kind": test.kind, "since": now.Add(-time.Hour), "verdict": test.verdict,
					"cutoff": now.Add(test.cutoff), "review_at": now.Add(test.review), "blocked_shapes": blocked},
				"dumps": []any{map[string]any{"index": 1, "copies": []any{map[string]any{
					"key": tableCopyPrepared, "role": campaignRolePrepare, "dead": dead, "recall": test.recall}}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			c := &campaign{st: &campaignState{}, now: func() time.Time { return now }}
			if err := json.Unmarshal(b, c.st); err != nil {
				t.Fatal(err)
			}
			if got := c.firstHolds("alone-32"); got != test.holds {
				t.Errorf("holds %t, want %t", got, test.holds)
			}
		})
	}
}

func TestCampaignFirstReviewKeepsItsTimes(t *testing.T) {
	t.Parallel()
	now := testCampaignSnapshot.Add(6 * time.Hour)
	at := func(d time.Duration) string { return stampUTC(now.Add(d)) }
	const reference = "dispatch://example/comment/repair"
	for _, test := range []struct {
		name    string
		gate    campaignFirstGate
		made    bool
		frozen  string
		flags   map[string]string
		refused string
		kind    string
		cutoff  time.Duration
	}{
		{name: "earlier cutoff", flags: map[string]string{"first-cutoff": at(time.Hour)}, kind: firstGateReview, cutoff: time.Hour},
		{name: "later cutoff", flags: map[string]string{"first-cutoff": at(3 * time.Hour)}, refused: at(2 * time.Hour)},
		{name: "cutoff once the first Job is made", made: true, flags: map[string]string{"first-cutoff": at(time.Hour)}, refused: "c1-first"},
		{name: "remade Job keeps the cutoff frozen", frozen: "original-first", flags: map[string]string{"first-cutoff": at(3 * time.Hour)}, refused: "original-first"},
		{name: "pause before the cutoff", flags: map[string]string{"first-pause": reference, "first-review": at(5 * time.Hour)}, kind: firstGatePause, cutoff: 2 * time.Hour},
		{name: "pause with no review time", flags: map[string]string{"first-pause": reference}, refused: "-first-review"},
		{name: "pause with a review time gone by", flags: map[string]string{"first-pause": reference, "first-review": at(-time.Hour)}, refused: "-first-review"},
		{name: "second pause", gate: campaignFirstGate{Kind: firstGatePause, PauseUsed: true, Reference: reference, ReviewAt: testTimeAt(now, 4*time.Hour)},
			flags: map[string]string{"first-pause": reference, "first-review": at(5 * time.Hour)}, refused: at(4 * time.Hour)},
		{name: "pause once the cutoff has come", gate: campaignFirstGate{Kind: firstGateReview, Cutoff: testTimeAt(now, -time.Hour)},
			flags: map[string]string{"first-pause": reference, "first-review": at(5 * time.Hour)}, refused: at(-time.Hour)},
		{name: "defect once the cutoff has come", gate: campaignFirstGate{Kind: firstGateReview, Cutoff: testTimeAt(now, -time.Hour)},
			flags: map[string]string{"first-defect": reference, "first-review": at(5 * time.Hour)}, kind: firstGateDefect, cutoff: -time.Hour},
		{name: "defect after the release", gate: campaignFirstGate{Kind: firstGateReleased, ReleasedAt: testTimeAt(now, -time.Hour)},
			flags: map[string]string{"first-defect": reference, "first-review": at(5 * time.Hour)}, refused: at(-time.Hour)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			g := test.gate
			if g.Kind == "" {
				g.Kind = firstGateReview
			}
			g.ComputedCutoff = testTimeAt(now, 2*time.Hour)
			if g.Cutoff == nil {
				g.Cutoff = g.ComputedCutoff
			}
			if test.frozen != "" {
				b, err := json.Marshal(map[string]string{"frozen_by": test.frozen})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(b, &g); err != nil {
					t.Fatal(err)
				}
			}
			first := &campaignJob{Name: "c1-first", Role: campaignRoleShape, Dump: 1, Shape: "n4-48", Kind: shapeKindFirst, State: jobQueued}
			if test.made {
				first.State, g.FrozenBy = jobRunning, first.Name
			}
			c := &campaign{out: io.Discard, now: func() time.Time { return now }, st: &campaignState{Config: campaignConfig{FirstAlone: "n4-48", FirstAuto: true},
				FirstGate: &g, Dumps: []*campaignDump{{Index: 1}}, Jobs: []*campaignJob{first}}}
			given := map[string]bool{}
			for name := range test.flags {
				given[name] = true
			}
			err := c.resumeFirst(given, test.flags["first-cutoff"], test.flags["first-pause"], test.flags["first-defect"], test.flags["first-review"])
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) {
					t.Errorf("ended with %v, want a refusal naming %s", err, test.refused)
				}
				if (test.made || test.frozen != "") && err != nil && !strings.Contains(err.Error(), at(2*time.Hour)) {
					t.Errorf("frozen cutoff refusal %v does not name its time %s", err, at(2*time.Hour))
				}
				return
			}
			if err != nil || g.Kind != test.kind || !g.Cutoff.Equal(now.Add(test.cutoff)) {
				t.Errorf("ended with %v, the hold %s and the cutoff %s, want %s and %s", err, g.Kind, g.Cutoff, test.kind, now.Add(test.cutoff))
			}
		})
	}
}

func testTimeAt(from time.Time, d time.Duration) *time.Time {
	at := from.Add(d)
	return &at
}

func TestCampaignMovesACountedChecksHostToItsNamedFallback(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48/first": {"job-fails"}})
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto", "-one-recall-check", "-recall-host", "n4-48,alone-32", "-no-controls")...)
	st := tc.stateNow()
	fallback, prepared := jobOfState(st, "alone-32", shapeKindFirst), copyOfState(st, 1, tableCopyPrepared)
	if fallback == nil || prepared.Recall == nil || len(prepared.Recall.Attempts) == 0 {
		t.Fatalf("the campaign whose first host failed ended with %v and ran no check of the prepared copy; it printed:\n%s", err, &tc.out)
	}
	if prepared.Recall.Fallback != fallback.Name || prepared.Recall.Attempts[0].Host != fallback.Name {
		t.Errorf("the check ran on %s with the fallback %q, want alone-32's first run %s", prepared.Recall.Attempts[0].Host, prepared.Recall.Fallback, fallback.Name)
	}
	for _, j := range st.Jobs {
		if hosts := j.Shape == "n4-48" || j.Shape == "alone-32" || j.Shape == "n4-48-inrow"; j.Role == campaignRoleShape && !hosts && slices.Contains(j.Args, "--pause-after-measured") {
			t.Errorf("%s's %s run pauses for a check that it does not host", j.Shape, j.Kind)
		}
	}
	if made := wave1Shapes(tc, st); len(made) < 2 || made[0] != "n4-48" || made[1] != "ep-32-cache" {
		t.Errorf("the campaign made %v, want ep-32-cache ahead of the others once n4-48's first run gave nothing", made)
	}
}

func TestCampaignAutomaticallyReleasesItsFirstDerivedRunAtTheCutoffAndAfterResume(t *testing.T) {
	t.Parallel()
	for _, resume := range []bool{false, true} {
		t.Run(map[bool]string{false: "continuous", true: "resumed after cutoff"}[resume], func(t *testing.T) {
			t.Parallel()
			outcome := "fail"
			if resume {
				outcome = "slow"
			}
			tc := newTestCampaign(t, map[string][]string{"n4-48/first": {outcome}})
			tc.cluster.crashWhen = func(st *campaignState) bool {
				if resume {
					return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Shape == "n4-48" && j.State == jobCreating })
				}
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
					return j.Role == campaignRoleShape && j.Shape != "n4-48" && j.State == jobCreating
				})
			}
			err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto",
				"-one-recall-check", "-recall-host", "n4-48,alone-32", "-no-controls")...)
			if !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("automatic first run ended with %v, want its deliberate crash; output:\n%s", err, &tc.out)
			}
			st := tc.stateNow()
			var gate struct {
				First struct {
					Cutoff   time.Time `json:"cutoff"`
					FrozenBy string    `json:"frozen_by"`
				} `json:"first_gate"`
			}
			b, _ := json.Marshal(st)
			if err := json.Unmarshal(b, &gate); err != nil || gate.First.Cutoff.IsZero() {
				t.Fatalf("no actual cutoff was recorded: %v %s", err, b)
			}
			if gate.First.FrozenBy != jobOfState(st, "n4-48", shapeKindFirst).Name {
				t.Errorf("cutoff frozen by %q, want the first run's Job", gate.First.FrozenBy)
			}
			if resume {
				if made := testShapeJobs(tc, func(j *campaignJob) bool { return j.State != jobQueued }); !slices.Equal(made, []string{"n4-48/first"}) {
					t.Fatalf("before cutoff made %v, want only the derived first run", made)
				}
				for _, j := range st.Jobs {
					if j.Role == campaignRoleDerive && j.Copy != "derive-1" {
						t.Errorf("moved unrelated copy %s before release", j.Copy)
					}
				}
				tc.clock.at = gate.First.Cutoff.Add(time.Minute)
				tc.cluster.crashWhen = func(st *campaignState) bool {
					return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
						return j.Role == campaignRoleShape && j.Shape != "n4-48" && j.State == jobCreating
					})
				}
				if err := tc.run("-state", tc.state, "-resume"); !errors.Is(err, errFakeCampaignCrash) {
					t.Fatalf("resume past cutoff ended with %v, want the next run's create; output:\n%s", err, &tc.out)
				}
				st = tc.stateNow()
			}
			made := 0
			for _, j := range st.Jobs {
				if j.Role == campaignRoleShape && j.Shape != "n4-48" && j.State != jobQueued {
					made++
					if j.CreatedAt.After(tc.clock.now()) {
						t.Errorf("run recorded in the future: %+v", j)
					}
				}
			}
			if made == 0 || tc.clock.now().Before(gate.First.Cutoff) {
				t.Errorf("made %d other runs at %s, cutoff %s", made, tc.clock.now(), gate.First.Cutoff)
			}
		})
	}
}

func TestCampaignFirstRunReleasesOnItsActualWindowVerdict(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"", "copy-at-end", "void-cpu", "flat", "job-fails", "files-lost"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{"n4-48/first": {outcome}})
			kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
				if job := tc.cluster.jobs[name]; outcome == "files-lost" && job.shape == "n4-48" {
					for _, file := range []string{campaignMeasuredFile, shapeRunRecordFile} {
						if err := os.Remove(filepath.Join(dir, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
					}
				}
			}}
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
					return j.Role == campaignRoleShape && j.Shape != "n4-48" && j.State == jobCreating
				})
			}
			host := "n4-48,alone-32"
			if outcome == "files-lost" {
				host = "alone-32"
			}
			err := tc.runOn(kube, tc.tools, append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto",
				"-one-recall-check", "-recall-host", host, "-no-controls")...)
			st := tc.stateNow()
			if !errors.Is(err, errFakeCampaignCrash) || st.FirstGate == nil || st.FirstGate.ReleasedAt == nil {
				t.Fatalf("first run %q ended with %v and no release: %s", outcome, err, &tc.out)
			}
			if !st.FirstGate.ReleasedAt.Before(*st.FirstGate.Cutoff) {
				t.Errorf("%q released at %s, want before its cutoff %s", outcome, st.FirstGate.ReleasedAt, st.FirstGate.Cutoff)
			}
			first := jobOfState(st, "n4-48", shapeKindFirst)
			if outcome != "job-fails" && outcome != "files-lost" {
				if _, err := os.Stat(filepath.Join(first.Dir, reportFile)); err != nil {
					t.Errorf("the first window's report is unavailable before release: %v", err)
				}
				if first.Judged {
					t.Error("the first gate changed the run's final judgment before recall decided it")
				}
			}
			unusable := outcome != "" && outcome != "copy-at-end"
			if (st.FirstGate.Verdict == firstVerdictUnusable) != unusable {
				t.Errorf("%q gave the verdict %s, want it unusable: %t", outcome, st.FirstGate.Verdict, unusable)
			}
			if unusable {
				made := wave1Shapes(tc, st)
				if len(made) < 2 || made[1] != "ep-32-cache" {
					t.Errorf("unusable first run made %v, want ep-32-cache next", made)
				}
			}
		})
	}
}

func TestCampaignFirstCutoffUsesActualFreshnessAndDeletion(t *testing.T) {
	t.Parallel()
	now := testCampaignSnapshot.Add(6 * time.Hour)
	for _, test := range []struct {
		name           string
		ready, deleted time.Duration
		want           time.Duration
		recall         bool
	}{
		{name: "copy deletion", ready: -time.Hour, deleted: 10 * time.Hour, want: 5*time.Hour + 20*time.Minute},
		{name: "inherited freshness", ready: -23 * time.Hour, deleted: 35 * time.Hour, want: 20 * time.Minute},
		{name: "host evidence before deletion", ready: -time.Hour, deleted: 10 * time.Hour, want: time.Hour + 12*time.Minute, recall: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			spec := campaignPlannedRun{Shape: "other", Kind: shapeKindFirst}
			cp := &campaignCopy{Key: tableCopyPrepared, Role: campaignRolePrepare, Job: "copy", Ready: testTimeAt(now, test.ready)}
			d := &campaignDump{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{cp}}
			c := &campaign{dir: t.TempDir(), now: func() time.Time { return now }, tools: tc.tools,
				table: shapeTable{Shapes: []tableShape{{Name: "other"}}, Fleet: tableFleet{Name: "fleet", Places: 2, Larger: &tableFleet{Name: "larger", Places: 2}}},
				st: &campaignState{Dumps: []*campaignDump{d}, Config: campaignConfig{
					FirstAlone: "first", FirstAuto: true, Clone: campaignDuration(10 * time.Minute), Warmup: campaignDuration(30 * time.Minute),
					Window: campaignDuration(time.Hour), RunLife: campaignDuration(12 * time.Hour),
					ScopeBytes: campaignPerShape{All: 3.6e12}, ColdReadRate: campaignPerShape{All: 2e9}},
					Jobs: []*campaignJob{{Name: "copy", Args: []string{"--delete-after", stampUTC(now.Add(test.deleted))}},
						{Role: campaignRoleShape, Dump: 1, Shape: "other", State: jobQueued, Planned: &spec}}}}
			if test.recall {
				c.st.Config.RecallCommand = "check"
				c.st.Config.RecallTime = campaignDuration(20 * time.Minute)
			}
			latest, err := c.firstLatest(t.Context(), d)
			if err != nil || !latest["other"].Equal(now.Add(test.want)) {
				t.Fatalf("latest %s, error %v, want %s", latest["other"], err, now.Add(test.want))
			}
		})
	}
}

func TestCampaignRepairReviewKeepsUnfitRunsOnTheirExistingCopies(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Shape == "n4-48" && j.State == jobCreating })
	}
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto",
		"-first-cutoff", stampUTC(testCampaignSnapshot.Add(100*time.Hour)),
		"-one-recall-check", "-recall-host", "n4-48,alone-32", "-no-controls")...)
	if !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("ended with %v, want the first run's deliberate crash: %s", err, &tc.out)
	}
	st := tc.stateNow()
	if !st.FirstGate.Cutoff.Equal(*st.FirstGate.ComputedCutoff) || !strings.Contains(tc.out.String(), "-first-cutoff") {
		t.Fatal("the later requested cutoff replaced the computed cutoff")
	}
	prepared := copyOfState(st, 1, tableCopyPrepared)
	review := prepared.Ready.Add(25 * time.Hour)
	before := st.Config
	tc.cluster.crashWhen = nil
	err = tc.run("-state", tc.state, "-resume", "-first-pause", "dispatch://example/comment/repair", "-first-review", stampUTC(review))
	st = tc.stateNow()
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "forecast") {
		t.Fatalf("review ended with %v, want a new forecast: %s", err, &tc.out)
	}
	if st.FirstGate.ReleasedAt == nil || !st.FirstGate.ReleasedAt.Equal(review) || len(st.FirstGate.BlockedShapes) != 6 {
		t.Errorf("review state %+v, want six shapes blocked at %s", st.FirstGate, review)
	}
	if made := testShapeJobs(tc, func(j *campaignJob) bool { return j.State != jobQueued }); !slices.Equal(made, []string{"n4-48/first"}) {
		t.Errorf("review made %v, want no other run", made)
	}
	if st.Config.CopyLife != before.CopyLife || st.Config.RunLife != before.RunLife || len(st.Dumps) != 1 {
		t.Error("the repair review extended a life or created a new dump")
	}
}

func TestCampaignFirstReviewKeepsAnInvalidCopyHeld(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"search-build-failed"}})
	err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto")...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits {
		t.Fatalf("invalid copy ended with %v, want its recorded fix: %s", err, &tc.out)
	}
	st := tc.stateNow()
	if !strings.Contains(err.Error(), "-search-index-fix "+copyOfState(st, 1, tableCopyPrepared).Instance+"@") {
		t.Errorf("invalid-copy wait %v does not name its fix flag and copy", err)
	}
	if made := testShapeJobs(tc, func(j *campaignJob) bool { return j.State != jobQueued }); len(made) != 0 {
		t.Errorf("invalid copy made shape runs %v", made)
	}
	if st.FirstGate.ReleasedAt != nil {
		t.Errorf("invalid copy was released at %s", st.FirstGate.ReleasedAt)
	}
}

func TestCampaignWithoutFirstAutoKeepsAJudgedRunWaitingForItsRecallFix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cp := &campaignCopy{Key: tableCopyPrepared, Instance: "example-copy", Recall: &campaignCopyRecall{
		Held: shapeRecallInvalid, FixWaits: "dispatch://example/comment/fix", File: filepath.Join(dir, "recall.json"),
		Attempts: []*campaignRecallAttempt{{Job: "check", Host: "host", Failure: "its result was not usable"}}}}
	c := &campaign{dir: dir, records: testRecordsOf(t, dir, "c1"), out: io.Discard, now: func() time.Time { return testCampaignSnapshot },
		st: &campaignState{Dumps: []*campaignDump{{Index: 1, Copies: []*campaignCopy{cp}}},
			Jobs: []*campaignJob{{Name: "host", Role: campaignRoleShape, Dump: 1, Shape: "first", Kind: shapeKindFirst,
				State: jobSucceeded, Measured: true, Judged: true, Fetched: true}, {Name: "check", Fetched: true}}}}
	if err := c.loseHosts(c.st.Dumps[0]); err != nil {
		t.Fatal(err)
	}
	if cp.Recall.HostLost != "" || cp.Recall.Held != shapeRecallInvalid || cp.Recall.FixWaits == "" {
		t.Errorf("a judged run awaiting its fix changed to %+v without -first-auto", cp.Recall)
	}
}

func TestCampaignFirstGateBelongsToItsDump(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		kind           string
		counted, holds bool
	}{
		{name: "released earlier dump", kind: firstGateReleased},
		{name: "counted first run on earlier dump", kind: firstGateReview, counted: true},
		{name: "unresolved earlier dump", kind: firstGateReview, holds: true},
		{name: "common defect survives a new dump", kind: firstGateDefect, counted: true, holds: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Shape == "n4-48" && j.State == jobCreating })
			}
			if err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto")...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("first create ended with %v", err)
			}
			st := tc.stateNow()
			g := st.FirstGate
			g.Kind, g.Cutoff, g.FrozenBy, g.BlockedShapes = test.kind, testTimeAt(tc.clock.now(), -time.Hour), "old-first", []string{"alone-32"}
			if test.kind == firstGateReleased {
				g.ReleasedAt = testTimeAt(tc.clock.now(), -time.Minute)
			}
			if test.kind == firstGateDefect {
				g.Reference, g.ReviewAt = "dispatch://example/comment/defect", testTimeAt(tc.clock.now(), time.Hour)
			}
			st.Config.FirstCutoff = testTimeAt(tc.clock.now(), -time.Hour)
			st.Dumps[0].Done = "the first dump ended"
			first := jobOfState(st, "n4-48", shapeKindFirst)
			first.State, first.Fetched, first.Measured, first.Decided = jobSucceeded, true, test.counted, test.counted
			out := filepath.Join(t.TempDir(), "shapes.json")
			if err := writeIndentedJSON(out, map[string]any{"shapes": []any{map[string]any{"name": "n4-48",
				"runs": []any{map[string]any{"dir": first.Dir, "counted": test.counted}}}}}); err != nil {
				t.Fatal(err)
			}
			st.Reports = []string{filepath.Dir(out)}
			now := tc.clock.now()
			st.Dumps = append(st.Dumps, &campaignDump{Index: 2, Snapshot: now, Copies: []*campaignCopy{
				{Key: tableCopyPrepared, Job: "second-copy", Ready: &now, Shapes: []string{"alone-32"}}}})
			spec := campaignPlannedRun{Shape: "alone-32", Kind: shapeKindFirst, Fleet: tc.table().Fleet.Name}
			st.Jobs = append(st.Jobs, &campaignJob{Name: "second-copy", Role: campaignRolePrepare, Dump: 2,
				Args: []string{"--delete-after", stampUTC(now.Add(35 * time.Hour))}},
				&campaignJob{Name: "second-run", Role: campaignRoleShape, Dump: 2, Shape: "alone-32", State: jobQueued, Planned: &spec})
			c := &campaign{dir: tc.state, st: st, table: tc.table(), tools: tc.tools, out: io.Discard, now: tc.clock.now,
				records: testRecordsOf(t, tc.state, st.ID)}
			if err := c.turnFirstGate(st.Dumps[1]); err != nil {
				t.Fatal(err)
			}
			if err := c.openFirstGate(t.Context(), st.Dumps[1]); err != nil {
				t.Fatal(err)
			}
			if got := c.firstHolds("alone-32"); got != test.holds {
				t.Errorf("later dump holds %t, want %t", got, test.holds)
			}
			if test.name == "unresolved earlier dump" && (st.FirstGate.FrozenBy != "" || st.FirstGate.Cutoff.Before(st.Dumps[1].Snapshot) || st.Config.FirstCutoff != nil) {
				t.Errorf("new dump inherited its old freeze or cutoff: %+v, requested %v", st.FirstGate, st.Config.FirstCutoff)
			}
			if test.kind == firstGateDefect && st.FirstGate.Reference != "dispatch://example/comment/defect" {
				t.Errorf("new dump discarded the common defect: %+v", st.FirstGate)
			}
		})
	}
}

func TestCampaignFirstReviewLetsExpiredCopiesMoveToTheNextDump(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"n4-48/first": {"fail"}})
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Shape == "n4-48" && j.State == jobCreating })
	}
	if err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("first create ended with %v", err)
	}
	st := tc.stateNow()
	deleted, _ := time.Parse(time.RFC3339, argAfter(jobOfName(st, copyOfState(st, 1, tableCopyPrepared).Job).Args, "--delete-after"))
	tc.cluster.crashWhen = nil
	var exit exitStatusError
	err := tc.run("-state", tc.state, "-resume", "-first-defect", "dispatch://example/comment/defect", "-first-review", stampUTC(tc.clock.now().Add(time.Hour)))
	if !errors.As(err, &exit) || exit.status != campaignExitWaits {
		t.Fatalf("the closed first gate ended with %v, want its defect wait: %s", err, &tc.out)
	}
	tc.clock.at = deleted.Add(time.Hour)
	err = tc.run("-state", tc.state, "-resume")
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("expired first copy ended with %v, want the next dump: %s", err, &tc.out)
	}
	st = tc.stateNow()
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.Shape != "n4-48" && j.Kind == shapeKindFirst && j.State != jobLate {
			t.Errorf("expired-copy run %s is %s, want late", j.Name, j.State)
		}
	}
	tc.clock.at = tc.clock.now().Add(time.Hour)
	err = tc.run(testNextDump(tc, "")...)
	if len(tc.stateNow().Dumps) != 2 || !errors.As(err, &exit) || exit.status != campaignExitWaits ||
		!strings.Contains(err.Error(), "dispatch://example/comment/defect") {
		t.Fatalf("the new dump ended with %v and state %+v, want the common defect still held", err, tc.stateNow().FirstGate)
	}
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
			return j.Dump == 2 && j.Role == campaignRoleShape && j.Shape != "n4-48" && j.State == jobCreating
		})
	}
	if err := tc.run("-state", tc.state, "-resume", "-first-passed", "dispatch://example/comment/valid"); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the word ended with %v, want a remaining run created: %s", err, &tc.out)
	}
}

func TestCampaignDoesNotCarryTheStartsCutoffPastAnUnmadeFirstGate(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails"}})
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare && j.Dump == 1 })
	}
	if err := tc.run(append(slices.Clone(tc.start), "-first-alone", "n4-48", "-first-auto", "-first-cutoff", stampUTC(tc.clock.now().Add(time.Hour)))...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("first copy create ended with %v", err)
	}
	prepared := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	job := jobOfName(tc.stateNow(), prepared.Job)
	if err := os.MkdirAll(job.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeIndentedJSON(filepath.Join(job.Dir, "prepare.json"), map[string]any{"steps": []campaignStep{
		{Step: "restore", StartedAt: stampUTC(job.CreatedAt), EndedAt: stampUTC(job.CreatedAt.Add(time.Hour))}}}); err != nil {
		t.Fatal(err)
	}
	tc.clock.at = tc.clock.now().Add(36 * time.Hour)
	err := tc.run("-state", tc.state, "-resume")
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the first dump ended with %v, want a new dump: %s", err, &tc.out)
	}
	tc.clock.at = tc.clock.now().Add(time.Hour)
	snapshot := tc.clock.now()
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Dump == 2 && j.Shape == "n4-48" && j.State == jobCreating })
	}
	if err := tc.run(testNextDump(tc, "")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the second dump ended with %v, want its first run created: %s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.FirstGate.Dump != 2 || st.FirstGate.Cutoff.Before(snapshot) || st.Config.FirstCutoff != nil {
		t.Errorf("second dump inherited the first cutoff: %+v, requested %v", st.FirstGate, st.Config.FirstCutoff)
	}
}
