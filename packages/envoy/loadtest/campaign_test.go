package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A run's planned prewarm is the copy's bytes in its scope over the read rate of its shape's last
// step-1 prewarm, a cut one included, never the base's control's, else over the dry run's.
func TestCampaignPlansAPrewarmAsTheScopesBytesOverTheLastStepOneRate(t *testing.T) {
	root := t.TempDir()
	c := &campaign{dir: root, st: &campaignState{Config: campaignConfig{
		ScopeBytes: campaignPerShape{All: 3.6e12, Named: map[string]float64{"ep-32-cache": 1.8e12}}, ColdReadRate: campaignPerShape{All: 2e9}}}}
	if a, b := c.plannedPrewarm("prod-32"), c.plannedPrewarm("ep-32-cache"); a != 30*time.Minute || b != 15*time.Minute {
		t.Errorf("with no run, prod-32 and ep-32-cache are planned at %v and %v, want 30m0s and 15m0s at the dry run's rate", a, b)
	}
	for i, run := range []struct {
		kind    shapeRunKind
		fetched bool
		rate    float64
	}{{shapeKindFirst, true, 4e9}, {shapeKindRerun, true, 1e9}, {shapeKindControl, true, 9e9}, {shapeKindSecond, false, 8e9}} {
		j := &campaignJob{Name: fmt.Sprintf("r%d", i), Role: campaignRoleShape, Shape: "prod-32", Kind: run.kind, Fetched: run.fetched,
			Dir: filepath.Join(root, fmt.Sprintf("r%d", i))}
		c.st.Jobs = append(c.st.Jobs, j)
		if err := os.MkdirAll(j.Dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeIndentedJSON(filepath.Join(j.Dir, campaignPrewarmRateFile), map[string]any{"rate_bytes_per_s": run.rate}); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.plannedPrewarm("prod-32"); got != time.Hour {
		t.Errorf("prod-32 is planned at %v, want 1h0m0s, its scope at the cut rerun's 1e9 bytes a second", got)
	}
}

// The prepared copy's runs clone once it is ready: the A' copy and the move to Hyperdisk ending
// later hold none of them, and their own runs clone once their copy is ready.
func TestCampaignClonesEachCopysRunsAtThatCopysReadyTime(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}, "derive-1": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	ended := map[string]time.Time{}
	var derive *campaignCopy
	for _, cp := range st.Dumps[0].Copies {
		ended[cp.Key] = tc.cluster.jobs[cp.Job].endedAt
		if cp.Role == campaignRoleDerive {
			derive = cp
		}
	}
	if derive == nil || !tc.cluster.jobs[derive.Job].createdAt.Before(ended[tableCopyAPrime]) || !ended[derive.Key].After(ended[tableCopyPrepared].Add(time.Hour)) {
		t.Errorf("the move to Hyperdisk is %+v, want it started at the prepared copy's freeze, before the A' copy ended (%s), and ending well after the prepared copy", derive, ended[tableCopyAPrime])
	}
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 {
			continue
		}
		serving, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape)
		created := tc.cluster.jobs[j.Name].createdAt
		switch {
		case serving.Key == tableCopyPrepared && !created.Before(ended[tableCopyAPrime]):
			t.Errorf("%s's first run was made at %s, once the A' copy ended (%s), want it at the prepared copy's ready time", j.Shape, created, ended[tableCopyAPrime])
		case serving.Key != tableCopyPrepared && created.Before(ended[serving.Key]):
			t.Errorf("%s's first run was made at %s, before its copy %s was ready (%s)", j.Shape, created, serving.Key, ended[serving.Key])
		}
	}
}

// Each place, as it frees, goes to the first run in campaign-plan's order whose copy is ready: the
// cheaper first, whatever the planned prewarms, and -first-wave-waits's first run last.
func TestCampaignGivesEachFreedPlaceToTheFirstReadyRunInCampaignPlansOrder(t *testing.T) {
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = slices.Delete(table["shapes"].([]any), 3, 4)
	table["fleet"].(map[string]any)["places"] = 4
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(tc.start, "-scope-bytes", "shared-64=7.2e12")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	wave1 := wave1Shapes(tc, st)
	if len(wave1) != 6 || !slices.Equal(wave1[4:], []string{"shared-64", "prod-32"}) || tc.cluster.atOnce["1"] != 4 {
		t.Errorf("wave 1 made %v, %d at once, want four at once and then shared-64, the dearest, and prod-32 last", wave1, tc.cluster.atOnce["1"])
	}
	if len(tc.cluster.yields) < 2 || tc.cluster.peak > 4 {
		t.Errorf("the runs told to end a step are %v, and %d went at once, want two at least, one for each run waiting for its place, and four at most", tc.cluster.yields, tc.cluster.peak)
	}
}

// No dump's window stops the campaign: a prepared copy ready too late for a clone of it within 24
// hours of the snapshot stops nothing and asks no question, its runs' 24 hours counted from its ready
// time. Each run is given the copy.json of the copy it clones, which start --reuse-copy brings up and
// whose ready_at its shape.json copies, and its start-by, 24 hours after that ready_at: an A' run the
// A' copy's, every other run the prepared copy's, n4-48's included, whose move leaves that file as
// its prepare wrote it, ready at its freeze.
func TestCampaignCountsEachRunsTwentyFourHoursFromItsCopysReadyTime(t *testing.T) {
	late := newTestCampaign(t, nil)
	late.clock.at = testCampaignSnapshot.Add(24*time.Hour - 25*time.Minute)
	late.cluster.frozenBefore = map[string]time.Duration{tableCopyPrepared: time.Minute}
	err := late.run(late.start...)
	var exit exitStatusError
	if st := late.stateNow(); (err != nil && (!errors.As(err, &exit) || exit.status != campaignExitNextDump)) || (st.Outcome != nil && st.Outcome.Named == "") || len(st.WindowQuestions) != 0 {
		t.Errorf("the campaign whose prepared copy was ready 6 minutes before 24 hours after its snapshot ended with %v, the outcome %+v and the window's questions %+v, want no stop and no question for the window's ruling; it printed:\n%s",
			err, st.Outcome, st.WindowQuestions, &late.out)
	}
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	prepared, move := copyOfState(st, 1, tableCopyPrepared), copyOfState(st, 1, "derive-1")
	if !move.Ready.After(prepared.Ready.Add(time.Hour)) {
		t.Fatalf("the move to Hyperdisk was ready at %s, the prepared copy at %s, want the move hours later", move.Ready, prepared.Ready)
	}
	made := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 1 || len(j.Args) == 0 {
			continue
		}
		made++
		from := tableCopyPrepared
		if j.Shape == "n4-48-inrow" {
			from = tableCopyAPrime
		}
		dir := filepath.Join(tc.state, "dumps", "1", "copies", from)
		frozen, _, err := readStepFile[struct {
			FrozenAt time.Time `json:"frozen_at"`
		}](filepath.Join(dir, "prepare.json"), "prepare", "a copy's prepare.json", false)
		if err != nil {
			t.Fatal(err)
		}
		reuse := argAfter(j.Args, "--reuse-copy")
		copied, _, err := readStepFile[struct {
			ReadyAt *time.Time `json:"ready_at"`
		}](reuse, "copy", "a run's copy.json", false)
		if err != nil || reuse != filepath.Join(dir, "copy.json") || copied.ReadyAt == nil || !copied.ReadyAt.Equal(frozen.FrozenAt) ||
			argAfter(j.Args, "--start-by") != stampUTC(frozen.FrozenAt.Add(24*time.Hour)) {
			t.Errorf("%s's %s run was given the copy.json %s (%v), ready at %v, and the start-by %s; want the copy %s's, ready at its freeze %s, and 24 hours after it",
				j.Shape, j.Kind, reuse, err, copied.ReadyAt, argAfter(j.Args, "--start-by"), from, frozen.FrozenAt)
		}
	}
	if made < 7 {
		t.Errorf("the campaign made %d runs on dump 1, want at least its seven first runs", made)
	}
}

// An A' run is judged on the A' copy's own copy.json: its step directory, as replay-mix makes it from
// the --reuse-copy file start --reuse-copy staged, gives loadgen judge -floors tenfold the A' copy's
// ready time, so run.ready_to_start_hours is the run's start less it, not less the prepared copy's.
func TestCampaignJudgesAnAPrimeRunFromTheAPrimeCopysReadyTime(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	run := jobOfState(st, "n4-48-inrow", shapeKindFirst)
	if run == nil || len(run.Args) == 0 {
		t.Fatalf("the campaign made no first run of the A' shape n4-48-inrow: %+v", run)
	}
	frozenAt := func(key string) time.Time {
		t.Helper()
		rec, _, err := readStepFile[struct {
			FrozenAt time.Time `json:"frozen_at"`
		}](filepath.Join(tc.state, "dumps", "1", "copies", key, "prepare.json"), "prepare", "a copy's prepare.json", false)
		if err != nil {
			t.Fatal(err)
		}
		return rec.FrozenAt
	}
	aprime, prepared := frozenAt(tableCopyAPrime), frozenAt(tableCopyPrepared)
	if !aprime.After(prepared.Add(time.Hour)) {
		t.Fatalf("the A' copy was frozen at %s, the prepared copy at %s, want the A' copy hours later", aprime, prepared)
	}
	measured, _, err := readStepFile[struct {
		ReplayStart time.Time `json:"replay_start"`
	}](filepath.Join(run.Dir, campaignMeasuredFile), "run", "a run's record", false)
	if err != nil {
		t.Fatal(err)
	}
	step := t.TempDir()
	copied, err := os.ReadFile(argAfter(run.Args, "--reuse-copy"))
	if err == nil {
		err = os.WriteFile(filepath.Join(step, copyRecordFile), copied, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	facts, err := readStepCopyFacts(step)
	if err != nil {
		t.Fatal(err)
	}
	start := measured.ReplayStart
	writeJudgeStepJSON(t, step, judgeInputFile, judgeInputJSON{Run: reportRun{Window: reportWindow{From: start, To: start.Add(time.Hour)}},
		Copy: facts, Load: &loadFacts{RunStart: start, WindowSeconds: 3600}})
	var exit exitStatusError
	if err := judgeCommand(context.Background(), []string{"-step", step, "-floors", floorsTenfold}, cloudsqlTestTokens, loggingPacing{}); err != nil && !errors.As(err, &exit) {
		t.Fatalf("loadgen judge -floors tenfold on the A' run's step: %v", err)
	}
	rep, _, err := readStepFile[report](filepath.Join(step, reportFile), "report", "the judge's report", false)
	if err != nil {
		t.Fatal(err)
	}
	m := measureByID(t, rep.Measures, measureRunReadyToStart)
	if m.Value == nil {
		t.Fatalf("the A' run's %s is unmeasured: %s", measureRunReadyToStart, m.Reason)
	}
	if want := start.Sub(aprime).Hours(); math.Abs(*m.Value-want) > 1e-9 {
		t.Errorf("the A' run's %s is %g (%s), want %g hours from the A' copy's ready time %s to the run's start %s, not %g from the prepared copy's",
			measureRunReadyToStart, *m.Value, m.Reason, want, aprime, start, start.Sub(prepared).Hours())
	}
}

// A copy's runs are timed from the ready time its copy.json names, the end of its build: a copy.json
// that names none stops the campaign, naming the copy, before any run of it is made.
func TestCampaignStopsOnACopyWhoseCopyJSONNamesNoReadyTime(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"unready"}})
	err := tc.run(tc.start...)
	if err == nil || !strings.Contains(err.Error(), "copy prepared") || !strings.Contains(err.Error(), "ready_at") {
		t.Errorf("the campaign whose prepared copy's copy.json names no ready time ended with %v, want it stopped naming the copy and its ready_at; it printed:\n%s", err, &tc.out)
	}
	for _, j := range tc.stateNow().Jobs {
		if j.Role == campaignRoleShape && j.Dump == 1 && len(j.Args) > 0 {
			t.Errorf("the run %s was made on a copy that names no ready time", j.Name)
		}
	}
}

// A prepared copy gone before it is ready takes with it the copies to be made from it not yet made,
// n4-48's move here, while the A' copy, made already, goes on. shapes-report is told each gone copy
// with -copy-died, but a move that failed itself, which its runs' own steps hold.
func TestCampaignTakesOnlyTheCopiesNotYetMadeWithAGonePreparedCopy(t *testing.T) {
	c := &campaign{dir: t.TempDir(), out: io.Discard, now: func() time.Time { return testCampaignSnapshot.Add(2 * time.Hour) }, st: &campaignState{
		Jobs: []*campaignJob{{Name: "c1a2c-d1-c1", Role: campaignRolePrepare, Dump: 1}, {Name: "c1a2c-d1-c2", Role: campaignRolePrepare, Dump: 1},
			{Name: "c1a2c-d2-c3", Role: campaignRoleDerive, Dump: 2}}}}
	d := &campaignDump{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Role: campaignRolePrepare, Job: "c1a2c-d1-c1"},
		{Key: tableCopyAPrime, Role: campaignRolePrepare, Job: "c1a2c-d1-c2"}, {Key: "derive-1", Role: campaignRoleDerive, Job: "c1a2c-d1-c3"}}}
	later := testCampaignSnapshot.Add(48 * time.Hour)
	failed := &campaignDump{Index: 2, Snapshot: later, Copies: []*campaignCopy{{Key: "derive-1", Role: campaignRoleDerive, Job: "c1a2c-d2-c3"}}}
	c.st.Dumps = []*campaignDump{d, failed}
	if err := c.copyDied(d, d.Copies[0], "its instance's life ended before it was ready"); err != nil {
		t.Fatal(err)
	}
	if err := c.copyDied(failed, failed.Copies[0], "its move failed"); err != nil {
		t.Fatal(err)
	}
	if d.Copies[1].Dead != "" || d.Copies[2].Dead == "" || d.Done != "" {
		t.Errorf("after the prepared copy was gone the A' copy is gone %q and the move %q, dump 1 done %q, want the move gone with it, the A' copy and the dump going on", d.Copies[1].Dead, d.Copies[2].Dead, d.Done)
	}
	want := []string{"-copy-died", tableCopyPrepared + "@" + stampUTC(testCampaignSnapshot), "-copy-died", "derive-1@" + stampUTC(testCampaignSnapshot)}
	if got := c.diedCopies(); !slices.Equal(got, want) {
		t.Errorf("shapes-report is told %v, want %v: not dump 2's move, which failed itself", got, want)
	}
}

// A dump whose first restore would start more than 24 hours after its snapshot makes nothing: its
// copies are void, and its runs go to the next dump, counting toward no stop and no hold.
func TestCampaignMakesNothingOnADumpPastItsCopiesTwentyFourHours(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		void  bool
	}{{"a restore within them", 24*time.Hour - time.Minute, false}, {"a restore past them", 24*time.Hour + time.Minute, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			c.clock.at = testCampaignSnapshot.Add(tc.after)
			err := c.run(c.start...)
			st := c.stateNow()
			var exit exitStatusError
			switch made := slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare }); {
			case made == tc.void:
				t.Errorf("the campaign starting %s after the snapshot made copies %t, want %t; it printed:\n%s", tc.after, made, !tc.void, &c.out)
			case tc.void && (!errors.As(err, &exit) || exit.status != campaignExitNextDump || st.Dumps[0].Done == "" || len(st.Stops) != 0 || st.Outcome != nil):
				t.Errorf("the campaign past its copies' 24 hours ended with %v, dump 1 done %q and the stops %+v, want its runs owed to the next dump and no stop", err, st.Dumps[0].Done, st.Stops)
			}
		})
	}
}

// A copy the sweeper deletes before it is ready sends its dump's runs to the next dump, counting
// toward no stop and no hold; one that dies on two dumps in a row is posted for the architect, and
// the next dump waits for the architect's ruling on it, -copy-ruling KEY@SNAPSHOT=REFERENCE.
func TestCampaignMovesTheRunsOfADeadCopyAndWaitsOnOneDeadTwice(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails", "job-fails"}})
	var exit exitStatusError
	dies := func(n int, args ...string) error {
		tc.cluster.crashWhen = func(st *campaignState) bool {
			return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare && j.Dump == n })
		}
		if err := tc.run(args...); !errors.Is(err, errFakeCampaignCrash) {
			t.Fatalf("dump %d ended with %v, want the pod replaced at its prepared copy's create; it printed:\n%s", n, err, &tc.out)
		}
		tc.clock.at = tc.clock.at.Add(36 * time.Hour)
		return tc.run("-state", tc.state, "-resume")
	}
	err := dies(1, tc.start...)
	st := tc.stateNow()
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump || copyOfState(st, 1, tableCopyPrepared).Dead == "" || len(st.Stops) != 0 || st.Outcome != nil {
		t.Fatalf("dump 1, whose prepared copy the sweeper deleted before it was ready, ended with %v, the copy %+v, the stops %+v and the outcome %+v, want its runs owed to the next dump and no stop; it printed:\n%s",
			err, copyOfState(st, 1, tableCopyPrepared), st.Stops, st.Outcome, &tc.out)
	}
	next := func(at time.Time) []string {
		return []string{"-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + stampUTC(at) + "/", "-dump-snapshot", stampUTC(at)}
	}
	second := tc.clock.now().Truncate(time.Second)
	err = dies(2, append([]string{"-state", tc.state, "-resume"}, next(second)...)...)
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-copy-ruling "+tableCopyPrepared+"@"+stampUTC(second)) {
		t.Fatalf("dump 2, whose prepared copy died again, ended with %v, want it waiting for the architect's ruling on the copy; it printed:\n%s", err, &tc.out)
	}
	third := tc.clock.now().Truncate(time.Second)
	if err := tc.run(append([]string{"-state", tc.state, "-resume"}, next(third)...)...); err == nil || !strings.Contains(err.Error(), "-copy-ruling") {
		t.Errorf("dump 3 with no ruling on the copy dead twice was taken with %v, want it refused", err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-copy-ruling", tableCopyPrepared+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/copy"); err == nil {
		t.Errorf("a ruling on dump 1's copy, which did not die on two dumps in a row up to it, was taken")
	}
	ruling := tableCopyPrepared + "@" + stampUTC(second) + "=dispatch://example/comment/copy"
	if err := tc.run("-state", tc.state, "-resume", "-copy-ruling", ruling); !errors.As(err, &exit) || exit.status != campaignExitNextDump || !slices.Equal(tc.stateNow().CopyRulings, []string{ruling}) {
		t.Errorf("the ruling on the copy dead twice ended with %v and the rulings %v, want it kept and the next dump owed the runs; it printed:\n%s", err, tc.stateNow().CopyRulings, &tc.out)
	}
}

// The headroom steps (step 3) are decided once, before a dump's first run, from its first wave
// planned with them: dropped where campaign-plan finds that a run waiting for a place has no room for
// them in its 24 hours, and where a run's clone of a copy would be made past that copy's life.
func TestCampaignDropsTheHeadroomStepsWhereACopysLifeHasNoRoomForThem(t *testing.T) {
	life := testCampaignSnapshot.Add(35 * time.Hour)
	c := &campaign{st: &campaignState{Config: campaignConfig{Clone: campaignDuration(10 * time.Minute)},
		Jobs: []*campaignJob{{Name: "c1a2c-d1-c1", Role: campaignRolePrepare, Dump: 1, Args: []string{"--delete-after", stampUTC(life)}}}}}
	d := &campaignDump{Index: 1, Copies: []*campaignCopy{{Key: tableCopyPrepared, Role: campaignRolePrepare, Job: "c1a2c-d1-c1", Shapes: []string{"prod-32"}}}}
	for _, tc := range []struct {
		name     string
		headroom bool
		clone    time.Time
		kept     bool
	}{
		{"every clone within the copy's life", true, life.Add(-20 * time.Minute), true},
		{"a clone past the copy's life", true, life.Add(-5 * time.Minute), false},
		{"a run waiting for a place with no room in its 24 hours", false, life.Add(-20 * time.Minute), false},
	} {
		plan := campaignPlanRead{Headroom: tc.headroom}
		plan.Waves = append(plan.Waves, struct {
			Runs []campaignPlanReadRun `json:"runs"`
		}{Runs: []campaignPlanReadRun{{Name: "prod-32", Kind: shapeKindFirst, CloneFits: true, CloneStart: tc.clone}}})
		if kept, why := c.headroomFits(d, plan); kept != tc.kept {
			t.Errorf("%s: the headroom steps kept %t (%s), want %t", tc.name, kept, why, tc.kept)
		}
	}
}

// The disks of the session count's worked values, and two on which IOPS, not throughput, sets it.
func TestCampaignPrewarmSessionsAreAQuarterOfTheDiskOverOneSessionsReads(t *testing.T) {
	for _, tc := range []struct {
		name        string
		scope       string
		iops, mibps float64
		probeMs     float64
		want        int
	}{
		{"PD-SSD at its caps", "graphs", 60000, 1200, 2, 3},
		{"production's 864 GB of PD-SSD", "graphs", 31920, 654.7, 2, 1},
		{"PD-SSD at 64 vCPUs or more", "graphs", 100000, 1200, 2, 3},
		{"PD-SSD at its caps, reranked", tableScopeRerank, 60000, 1200, 2, 3},
		{"production's disk, reranked", tableScopeRerank, 31920, 654.7, 2, 1},
		{"a disk of few IOPS", "graphs", 8000, 1200, 2, 2},
		{"a fast probe budget", tableScopeRerank, 60000, 1200, 0.1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prewarmSessions(tc.scope, tc.iops, tc.mibps, campaignSessionMiBps, tc.probeMs); got != tc.want {
				t.Errorf("prewarmSessions(%s, %g IOPS, %g MiB/s, probe %g ms) = %d, want %d", tc.scope, tc.iops, tc.mibps, tc.probeMs, got, tc.want)
			}
		})
	}
}

func TestCampaignStopsWhenThePreparedCopyFails(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails"}})
	err := tc.run(tc.start...)
	var status exitStatusError
	if !errors.As(err, &status) || status.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want its stop's exit %d", err, campaignExitStopped)
	}
	if st := tc.stateNow(); st.Outcome == nil || !strings.Contains(st.Outcome.Stopped, "BackoffLimitExceeded") || len(shapeJobs(st, 0)) != 0 {
		t.Fatalf("the outcome is %+v with shape Jobs %v, want a stop naming the copy's failure and no shape run", st.Outcome, shapeJobs(st, 0))
	}
}

func TestCampaignRefusesBeforeItsFirstCreate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testCampaign)
		names  string
	}{
		{"a stub with no -query-delays", func(c *testCampaign) { c.tools.help = "usage: loadgen stub-embed\n" }, "-query-delays"},
		{"a warm-up under 30 minutes", func(c *testCampaign) { c.start[slices.Index(c.start, "-warmup")+1] = "29m" }, "-warmup"},
		{"no session read rate", func(c *testCampaign) { c.start = append(c.start, "-prewarm-session-mibps", "0") }, "-prewarm-session-mibps"},
		{"no scope bytes for every run", func(c *testCampaign) { c.start[slices.Index(c.start, "-scope-bytes")+1] = "prod-32=3.6e12" }, "-scope-bytes"},
		{"no neighbour tier with a shape alone", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-tier")+1] = "" }, "-neighbour-tier"},
		{"a first-wave wait of no shape", func(c *testCampaign) { c.start = append(c.start, "-first-wave-waits", "db-huge-1") }, "-first-wave-waits"},
		{"a cold read rate of no shape", func(c *testCampaign) { c.start = append(c.start, "-cold-read-rate", "db-huge-1=2e9") }, "db-huge-1"},
		{"an older main commit as the base", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-base-commit")+1] = testOlderMainCommit
		}, testBaseCommit},
		{"a table with no rule", func(c *testCampaign) { c.tools.unruled = []string{"example_unruled"} }, "example_unruled"},
		{"no storage quota and no cap", func(c *testCampaign) { c.cluster.storage = 0 }, "-campaign-storage-cap"},
		{"a cap with no source", func(c *testCampaign) { c.start = append(c.start, "-campaign-storage-cap", "2052Gi") }, "-campaign-storage-cap-source"},
		{"a cap of no size", func(c *testCampaign) {
			c.start = append(c.start, "-campaign-storage-cap", "plenty", "-campaign-storage-cap-source", "dispatch://example/1")
		}, "-campaign-storage-cap"},
		{"no hub growth", func(c *testCampaign) {
			i := slices.Index(c.start, "-hub-growth")
			c.start = slices.Delete(c.start, i, i+2)
		}, "-hub-growth"},
		{"no dry run's collection time", func(c *testCampaign) { c.start = dropFlags(c.start, "-after-hour-collection") }, "-after-hour-collection"},
		{"no dry run's restart time", func(c *testCampaign) { c.start = dropFlags(c.start, "-after-hour-restart") }, "-after-hour-restart"},
		{"an item 2 bound of nothing", func(c *testCampaign) { c.start = append(c.start, "-after-hour-bound", "0s") }, "-after-hour-bound"},
		{"a hub growth with a stream of no growth", func(c *testCampaign) {
			hub := testHubStreams(testHubGrowth)
			delete(hub["streams"].([]any)[1].(map[string]any), "growth_bytes_per_hour")
			b, err := json.Marshal(hub)
			if err == nil {
				err = os.WriteFile(c.start[slices.Index(c.start, "-hub-growth")+1], b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "growth_bytes_per_hour"},
		{"a hub growth beside -dry-run", func(c *testCampaign) { c.start = append(c.start, "-dry-run") }, "-hub-growth"},
		{"no degraded causes", func(c *testCampaign) { c.start = dropFlags(c.start, "-degraded-causes") }, "-degraded-causes"},
		{"degraded causes beside -dry-run", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-hub-growth", "-recall-dry-run"), "-dry-run")
		}, "-degraded-causes"},
		{"degraded causes of more answers than the route's", func(c *testCampaign) {
			testDegradedCauses(t, filepath.Dir(c.start[slices.Index(c.start, "-degraded-causes")+1]), map[string]int64{searchClassBusy: testDegradedAnswers + 1})
		}, testDegradedRoute},
		{"a ruling on degraded causes at the start", func(c *testCampaign) {
			c.start = append(c.start, "-degraded-ruling", "dispatch://example/comment/degraded")
		}, "-degraded-ruling comes with -resume"},
		{"a window's ruling at the start", func(c *testCampaign) {
			c.start = append(c.start, "-window-ruling", "prod-32=first:dispatch://example/comment/window")
		}, "-window-ruling comes with -resume"},
		{"a ruling on a database's load at the start", func(c *testCampaign) {
			c.start = append(c.start, "-load-ruling", "dispatch://example/comment/load")
		}, "-load-ruling comes with -resume"},
		{"a catalog store beside a directory of snapshots", func(c *testCampaign) {
			c.start = append(c.start, "-catalog-store", "gs://example-bucket/catalog")
		}, "-catalog-store"},
		{"neither a catalog store nor a directory of snapshots", func(c *testCampaign) { c.start = dropFlags(c.start, "-catalog-snapshots") }, "-catalog-store"},
		{"a catalog store that is no Cloud Storage URL", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-catalog-snapshots"), "-catalog-store", "example-bucket/catalog")
		}, "gs://BUCKET"},
		{"the catalog flag neighbour-schema no longer takes", func(c *testCampaign) {
			b, err := json.Marshal([]string{"-schema-at", "0123456789abcdef", "-catalog", "/example/catalog.json"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-neighbour-schema-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-catalog"},
		{"snapshots among neighbour-schema's flags, which the campaign gives it", func(c *testCampaign) {
			b, err := json.Marshal([]string{"-schema-at", "0123456789abcdef", "-catalog-snapshots=/example/snapshots"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-neighbour-schema-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-catalog-snapshots"},
		{"no dry run's steps", func(c *testCampaign) { c.start = dropFlags(c.start, "-dry-run-steps") }, "-dry-run-steps"},
		{"a dry run's step with no end", func(c *testCampaign) {
			b, err := json.Marshal(map[string]any{"steps": []any{map[string]any{"step": "restore", "started_at": "2026-12-18T06:10:00Z", "ended_at": ""}}})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-dry-run-steps"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "-dry-run-steps"},
		{"a ten-times record timing no step", func(c *testCampaign) {
			path := filepath.Join(t.TempDir(), "ten-times-prepare.json")
			if err := os.WriteFile(path, []byte(`{"steps": []}`), 0o644); err != nil {
				t.Fatal(err)
			}
			c.start = append(c.start, "-ten-times-steps", path)
		}, "-ten-times-steps"},
		{"a head whose store writes no leg's drop", func(c *testCampaign) {
			c.tools.migrations = map[string]string{campaignMigrations + "/20261222000000_related_checks_legs.up.sql": "ALTER TABLE related_checks ADD COLUMN cross_project_ms integer;\n"}
		}, "cross_project_dropped, cross_project_drop_reason"},
		{"a room too small for one least store", func(c *testCampaign) { c.cluster.storage = 400 << 30 }, "ep-32-cache's first run's least store takes"},
		{"a quota of fewer claims than one hub", func(c *testCampaign) { c.cluster.claims = 2 }, "leaves the campaign 2 claims"},
		{"a given time whose attempt and rerun do not fit an instance's life", func(c *testCampaign) {
			c.start[slices.Index(c.start, "-recall-time")+1] = "16h"
		}, "does not fit"},
		{"a depth with no constant", func(c *testCampaign) {
			i := slices.Index(c.start, "issue_x=api.issue_x")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "issue_x"},
		{"an empty neighbour prefix", func(c *testCampaign) { c.start[slices.Index(c.start, "-neighbour-prefix")+1] = "" }, "-neighbour-prefix"},
		{"no mark", func(c *testCampaign) { c.start = dropFlags(c.start, "-mark-sql") }, "-mark-sql"},
		{"a psql reference from no commit", func(c *testCampaign) { c.start = dropFlags(c.start, "-recall-commit") }, "-recall-commit"},
		{"a check version no dry run ran", func(c *testCampaign) {
			if err := os.WriteFile(argAfter(c.start, "-recall-command"), []byte("psql -X -f meaning-recall-check.sql \"$COPY_DSN\" # v2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "no dry run ran this check version"},
		{"a dry run that passed no documents' cap", func(c *testCampaign) {
			path := argAfter(c.start, "-recall-dry-run")
			proof, _, err := readStepFile[campaignCheckProof](path, "dry-run check", "a dry-run-check.json", false)
			if err == nil {
				proof.Inputs = slices.DeleteFunc(proof.Inputs, func(n string) bool { return n == "document_cap" })
				var b []byte
				if b, err = json.Marshal(proof); err == nil {
					err = os.WriteFile(path, b, 0o644)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "passed its check no document_cap"},
		{"the filter count bound and cap of no kind, as the old check took them", func(c *testCampaign) {
			for _, name := range []string{"document_t", "document_cap", "comment_t", "comment_cap"} {
				i := slices.Index(c.start, name+"=api."+name)
				c.start = slices.Delete(c.start, i-1, i+1)
			}
			c.start = append(c.start, "-depth-constant", "t=api.t", "-depth-constant", "cap=api.cap")
		}, "document_t"},
		{"no constant for the documents' filter count bound", func(c *testCampaign) {
			i := slices.Index(c.start, "document_t=api.document_t")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "document_t"},
		{"no constant for the comments' cap", func(c *testCampaign) {
			i := slices.Index(c.start, "comment_cap=api.comment_cap")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "comment_cap"},
		{"no constant for the documents' row bound", func(c *testCampaign) {
			i := slices.Index(c.start, "document_r=api.document_r")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "document_r"},
		{"no constant for the comments' row bound", func(c *testCampaign) {
			i := slices.Index(c.start, "comment_r=api.comment_r")
			c.start = slices.Delete(c.start, i-1, i+1)
		}, "comment_r"},
		{"a malformed constant for the row bound", func(c *testCampaign) {
			c.start[slices.Index(c.start, "document_r=api.document_r")] = "document_r=document_r"
		}, "document_r=document_r"},
		{"request lines with no degraded mark", func(c *testCampaign) {
			path := filepath.Join(filepath.Dir(c.state), "request-lines.log")
			if err := os.WriteFile(path, []byte(strings.Join(searchAnswers(testCampaignSnapshot, 3, ""), "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}, searchDegradedField},
		{"no schedule", func(c *testCampaign) { c.start = dropFlags(c.start, "-schedule") }, "-schedule FILE is required"},
		{"a full count with no schedule", func(c *testCampaign) {
			c.start = append(dropFlags(testDryRunStart(c.start), "-schedule"), "-rehearsal", "no schedule yet")
		}, "-schedule-full-count goes with -schedule"},
		{"a rehearsal that is no dry run", func(c *testCampaign) {
			c.start = append(dropFlags(c.start, "-schedule", "-schedule-full-count"), "-rehearsal", "no schedule yet")
		}, "-rehearsal goes with -dry-run"},
		{"a schedule of an hour not wholly read", func(c *testCampaign) {
			doc := testSchedule(46)
			doc.Source.Complete = false
			b, err := json.Marshal(doc)
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-schedule"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "source.complete"},
		{"a scheduled window past the hour", func(c *testCampaign) { c.start[slices.Index(c.start, "-window")+1] = "61m" }, "-window 1h1m0s"},
		{"a scheduled window of part of a minute", func(c *testCampaign) { c.start[slices.Index(c.start, "-window")+1] = "90s" }, "-window 1m30s"},
		{"a schedule start minute among the replay's flags", func(c *testCampaign) {
			b, err := json.Marshal([]string{"--mix", "/example/mix.json", "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak",
				"--schedule-start-minute", "3"})
			if err == nil {
				err = os.WriteFile(argAfter(c.start, "-replay-args"), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "--schedule-start-minute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			tc.change(c)
			err := c.run(c.start...)
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the campaign with %s ended with %v, want a refusal naming %s", tc.name, err, tc.names)
			}
			if len(c.cluster.creates) != 0 {
				t.Errorf("the campaign with %s made %v", tc.name, c.cluster.creates)
			}
		})
	}
}

// A scheduled window holds the schedule's busiest minute as its eighth, or as its last where it is
// shorter, moved to stay inside the hour.
func TestCampaignScheduledWindowHoldsTheBusiestMinuteEighth(t *testing.T) {
	for _, c := range []struct {
		busiest int
		window  time.Duration
		want    int
	}{{46, 15 * time.Minute, 39}, {3, 15 * time.Minute, 0}, {58, 15 * time.Minute, 45}, {46, time.Hour, 0}, {20, 5 * time.Minute, 16}, {59, time.Minute, 59}} {
		if got := scheduleWindowStart(c.busiest, c.window); got != c.want {
			t.Errorf("a %s window around the busiest minute %d starts at minute %d, want %d", c.window, c.busiest, got, c.want)
		}
	}
}

// A dry run started as a rehearsal runs with no schedule, and hands the rehearsal to every shapes
// report and to its result, so no record of it reads as the dry run's own.
func TestCampaignRehearsalRunsWithNoScheduleAndSaysSo(t *testing.T) {
	tc := newTestCampaign(t, nil)
	why := "the head carries no pass indexes yet"
	tc.start = append(dropFlags(testDryRunStart(tc.start), "-schedule", "-schedule-full-count"), "-rehearsal", why)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the rehearsal ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if st.Config.Rehearsal != why || st.Config.Schedule != "" {
		t.Errorf("the rehearsal's state records the rehearsal %q and the schedule %q, want %q and none", st.Config.Rehearsal, st.Config.Schedule, why)
	}
	runs := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		runs++
		for _, flag := range []string{"--schedule", "--schedule-start-minute", "--neighbour-start-minute"} {
			if slices.Contains(tc.cluster.jobs[j.Name].args, flag) {
				t.Errorf("the rehearsal's run %s takes %s: %v", j.Name, flag, tc.cluster.jobs[j.Name].args)
			}
		}
	}
	if runs == 0 || len(tc.tools.reports) == 0 {
		t.Fatalf("the rehearsal made %d runs and %d shapes reports, want some of each", runs, len(tc.tools.reports))
	}
	for _, args := range tc.tools.reports {
		if argAfter(args, "-rehearsal") != why {
			t.Errorf("the rehearsal's shapes report took %v, want -rehearsal %q", args, why)
		}
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile)); err != nil || !strings.Contains(string(b), "a rehearsal ("+why+")") {
		t.Errorf("the rehearsal's %s does not say it is one: %v\n%s", campaignResultFile, err, b)
	}
}

// Step 4's planned prewarm end reads the copy's scope at step 1's read rate scaled by step 4's
// sessions over step 1's, step 1's being the count the servers' first start carries: production's
// rule on the shape's disk at the shape's scope, as step 4's is at its own step's scope.
func TestCampaignPlansStepFourAtItsOwnSessionCount(t *testing.T) {
	table := testShapeTable()
	large := testTableShapeAt(table, 1)
	large["scope"], large["restarts"] = tableScopeRerank, []any{"restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs"}
	c := testStoreCampaign(t, table)
	c.st.Config.PrewarmProbeMs = 0.1
	for _, tc := range []struct {
		shape     string
		one       int
		rate, end float64
	}{{"prod-32", 3, 2e9, 1800}, {"large-48", 1, 6e9, 600}} {
		shape, _ := c.table.shape(tc.shape)
		p := c.prewarmPlan(shape, campaignPlannedRun{Shape: tc.shape, Kind: shapeKindFirst})
		s := p.step4
		if s == nil || s.Step != "restart" || s.Sessions != 3 || s.StepOneSessions != tc.one || s.StepOneRate != 2e9 || s.Rate != tc.rate || s.PlannedEndS != tc.end {
			t.Errorf("%s's step 4 is planned as %+v, want 3 sessions against step 1's %d, the 2 GB/s step-1 rate scaled to %g B/s, ending at %g s", tc.shape, s, tc.one, tc.rate, tc.end)
		}
	}
}

// A run at the head's build starts its servers with the settings production's deployment sets for
// its shape, each by production's rule from the shape's table entry, carries the session count on
// each restart too, and leaves the gauge's connection name to cluster.sh, which knows the clone; the
// base's control carries none of them.
func TestCampaignStartsEachRunWithProductionsSettingsForItsShape(t *testing.T) {
	table := testShapeTable()
	prod, n4, inrow, small := testTableShapeAt(table, 0), testTableShapeAt(table, 3), testTableShapeAt(table, 4), testTableShapeAt(table, 6)
	prod["read_limit_iops"], prod["read_limit_mibps"] = 31920, 654.7
	n4["read_limit_iops"], n4["read_limit_mibps"] = 70000, 1200
	inrow["read_limit_iops"], inrow["read_limit_mibps"] = 6000, 1200
	small["tier"] = "db-custom-2-7680"
	c := testStoreCampaign(t, table)
	c.dir, c.now = t.TempDir(), func() time.Time { return testCampaignSnapshot }
	c.st.Config.Project, c.st.Config.DispatchImage, c.st.Config.Namespace = "example-project", "example.invalid/envoy@sha256:aa", "dispatch-scratch"
	c.st.Config.PrewarmAt = campaignDuration(5 * time.Minute)
	c.st.Checks = &campaignChecks{BaseImage: "example.invalid/envoy@sha256:bb"}
	ready := testCampaignSnapshot.Add(time.Hour)
	d := &campaignDump{Index: 1, Copies: []*campaignCopy{
		{Key: tableCopyPrepared, Role: campaignRolePrepare, Instance: "loadtest-prep", Ready: &ready, Shapes: []string{"prod-32", "ep-32-cache", "shared-64", "alone-64"}},
		{Key: tableCopyAPrime, Role: campaignRolePrepare, Instance: "loadtest-aprime", Ready: &ready, Shapes: []string{"n4-48-inrow"}},
		{Key: "derived-1", Role: campaignRoleDerive, Instance: "loadtest-derived", Ready: &ready, Shapes: []string{"n4-48"}},
	}}
	pairs := func(args []string, flag string) map[string]string {
		out := map[string]string{}
		for k, a := range args {
			if a == flag && k+1 < len(args) {
				name, value, _ := strings.Cut(args[k+1], "=")
				out[name] = value
			}
		}
		return out
	}
	settings := func(memory, cpus, scope, sessions string) map[string]string {
		return map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY": memory, "DISPATCH_MEANING_GRAPH_BUILD_CPUS": cpus,
			"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": "0", "DISPATCH_INDEX_UPKEEP_TABLES": "public.meaning_vectors_p_*",
			"DISPATCH_MEANING_PREWARM_SCOPE": scope, "DISPATCH_MEANING_PREWARM_SESSIONS": sessions}
	}
	for _, tc := range []struct {
		shape string
		want  map[string]string
	}{
		{"prod-32", settings("52GB", "4", "graphs", "1")},
		{"n4-48", settings("96GB", "6", "graphs", "3")},
		{"n4-48-inrow", settings("96GB", "6", "graphs", "2")},
		{"ep-32-cache", settings("64GB", "4", tableScopeRerank, "3")},
		{"shared-64", settings("1920MB", "1", "graphs", "3")},
		{"alone-64", settings("104GB", "8", "graphs", "3")},
	} {
		kind := shapeKindFirst
		if tc.shape == "alone-64" {
			kind = shapeKindLadder
		}
		args, restarts, _, err := c.shapeArgs(d, campaignPlannedRun{Shape: tc.shape, Kind: kind, Fleet: c.table.Fleet.Name, Job: "r-" + tc.shape}, 1, nil, false)
		if err != nil {
			t.Fatalf("%s: %v", tc.shape, err)
		}
		if got := pairs(args, "--production-env"); !maps.Equal(got, tc.want) {
			t.Errorf("%s's run starts its servers with production's settings %v, want %v", tc.shape, got, tc.want)
		}
		if got := pairs(args, "--dispatch-env"); len(got) != 0 {
			t.Errorf("%s's run takes --dispatch-env %v, which its table entry does not set", tc.shape, got)
		}
		if got := argAfter(args, "--database-gauge-project"); got != "example-project" {
			t.Errorf("%s's run takes --database-gauge-project %q, want -project's example-project, whose clone the gauge reads", tc.shape, got)
		}
		if len(restarts) == 0 {
			t.Errorf("%s's %s run takes no restart", tc.shape, kind)
		}
		for _, s := range restarts {
			if want := tc.want["DISPATCH_MEANING_PREWARM_SESSIONS"]; strconv.Itoa(s.Sessions) != want || !strings.Contains(s.Restart, "DISPATCH_MEANING_PREWARM_SESSIONS="+want) {
				t.Errorf("%s's restart %s carries %d sessions, want the first start's %s", tc.shape, s.Restart, s.Sessions, want)
			}
		}
	}
	args, _, _, err := c.shapeArgs(d, campaignPlannedRun{Shape: "prod-32", Kind: shapeKindControl, Fleet: c.table.Fleet.Name, Job: "r-control"}, 1, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(args, "--production-env") || slices.Contains(args, "--database-gauge-project") || slices.Contains(args, "--dispatch-env") {
		t.Errorf("the base's control takes settings of the head's build: %v", args)
	}
}

// A run's 24 hours run from its copy's ready time, n4-48's from the prepared copy's: an n4-48 whose
// move ends too late for its clone to be made and patched within them is never made, late from its
// own steps, the plan says so, and the next dump owes it, planned first with the last report's owed
// runs (-previous). campaign-plan plans a copy still under way as ready at its Job's create plus
// -copy-time, not now.
func TestCampaignMakesNoRunWhoseCopyIsReadyTooLate(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"derive-1": {"slow"}})
	tc.start[slices.Index(tc.start, "-copy-time")+1] = "30m"
	tc.start[slices.Index(tc.start, "-poll")+1] = "40m"
	err := tc.run(tc.start...)
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the late runs; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	n4 := jobOfState(st, "n4-48", shapeKindFirst)
	if n4 == nil || n4.State != jobLate || !strings.Contains(n4.Late, "its own steps") || tc.cluster.jobs[n4.Name] != nil {
		t.Fatalf("n4-48's first run is %+v, want it never made, late from its own steps", n4)
	}
	w := st.Waves[slices.IndexFunc(st.Waves, func(w *campaignWaveState) bool { return w.Dump == 1 && w.Wave == n4.Wave })]
	plan, _, _ := readStepFile[struct {
		Waves []struct {
			Runs []struct {
				CopyFits  bool `json:"copy_fits"`
				CloneFits bool `json:"clone_fits"`
			} `json:"runs"`
		} `json:"waves"`
	}](w.Plan, "plan", "a campaign-plan output", false)
	if r := plan.Waves[0].Runs[n4.Planned.PlanIndex]; r.CopyFits || r.CloneFits {
		t.Errorf("the plan says n4-48's first run fits its own steps %t and its clone %t, want neither", r.CopyFits, r.CloneFits)
	}
	move := copyOfState(st, 1, "derive-1")
	want := "derive-1=n4-48@" + stampUTC(tc.cluster.jobs[move.Job].createdAt.Add(30*time.Minute))
	args := tc.tools.plans[slices.IndexFunc(tc.tools.plans, func(a []string) bool { return filepath.Base(argAfter(a, "-out")) == "plan.json" })]
	var moves []string
	for k, a := range args {
		if a == "-move" {
			moves = append(moves, args[k+1])
		}
	}
	if !slices.Contains(moves, want) {
		t.Errorf("dump 1's plan took -move %q, want %q, the move's create plus -copy-time", moves, want)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	before := len(tc.tools.plans)
	_ = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339))
	previous := ""
	for _, args := range tc.tools.plans[before:] {
		previous = cmp.Or(previous, argAfter(args, "-previous"))
	}
	owed, _, err := readStepFile[campaignReport](previous, "report", "a shapes-report output", false)
	if err != nil || !slices.ContainsFunc(owed.NextDump, func(n campaignOwedEntry) bool { return n.Shape == "n4-48" }) {
		t.Errorf("dump 2's plan took -previous %q holding %+v (%v), want the owed n4-48 run", previous, owed.NextDump, err)
	}
}

// A copy whose recall check passes on neither of two dumps in a row, whatever its end, an invalid
// check included, stops its runs; the prepared copy's stops the campaign, posted for the architect.
func TestCampaignStopsOnAPreparedCopyWithNoPassOnTwoDumps(t *testing.T) {
	for _, second := range []string{"recall-miss", "recall-invalid"} {
		t.Run(second, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss", second}})
			var exit exitStatusError
			if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
				t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
			}
			snapshot := tc.clock.now().Truncate(time.Second)
			const head = "fedcba9876543210"
			tc.tools.depths[head] = 4000
			err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
				"-dump-snapshot", snapshot.Format(time.RFC3339), "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
			st := tc.stateNow()
			if !errors.As(err, &exit) || exit.status != campaignExitStopped || st.Outcome == nil ||
				!slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
					return s.Copy != "" && strings.Contains(s.Reason, "passed on neither of two dumps")
				}) {
				t.Errorf("dump 2 ended with %v, the outcome %+v and the stops %+v, want the campaign stopped on the prepared copy's two checks with no pass; it printed:\n%s", err, st.Outcome, st.Stops, &tc.out)
			}
		})
	}
}

// The psql reference runs beside its two files, each under its own name, with the restoring
// login's DSN alone in COPY_DSN, the host's address, production's, the head's and main's commits and
// the copy's multiple in its env, and as psql -v the server build's 20 depths, the guard's two
// prefixes and its copy's frozen_at, a derived copy's its prepared copy's; every restore is marked
// and guarded with the files and the neighbour prefix it is given.
func TestCampaignGivesThePsqlReferenceItsFilesEnvAndVariables(t *testing.T) {
	tc := newTestCampaign(t, nil)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	inputs := filepath.Join(tc.state, "inputs", "recall", st.RecallVersions[0].Hash)
	prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	derived := 0
	for _, cp := range st.Dumps[0].Copies {
		if cp.Role == campaignRoleDerive {
			derived++
			if cp.FrozenAt == nil || !cp.FrozenAt.Equal(*prepared.FrozenAt) {
				t.Errorf("the derived copy %s keeps frozen_at %v, want its prepared copy's %v", cp.Key, cp.FrozenAt, prepared.FrozenAt)
			}
		}
		if cp.Role == campaignRolePrepare {
			args := tc.cluster.jobs[cp.Job].args
			if argAfter(args, "--mark-sql") != filepath.Join(tc.state, "inputs", "mark.sql") || argAfter(args, "--guard-sql") != filepath.Join(tc.state, "inputs", "guard.sql") ||
				argAfter(args, "--neighbour-prefix") != "example_neighbour_" {
				t.Errorf("the copy %s's prepare takes --mark-sql %q, --guard-sql %q and --neighbour-prefix %q, want the kept files and the prefix", cp.Key,
					argAfter(args, "--mark-sql"), argAfter(args, "--guard-sql"), argAfter(args, "--neighbour-prefix"))
			}
		}
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		if argAfter(args, "--command-file") != filepath.Join(inputs, "meaning-recall-check.sh") ||
			!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(inputs, "meaning-recall-check.sql"), filepath.Join(inputs, "meaning-recall-worker.sql")}) {
			t.Errorf("the copy %s's check runs %q beside %q, want the kept files under their own names", cp.Key, argAfter(args, "--command-file"), checkArgs(args, "--check-input"))
		}
		env := checkArgs(args, "--check-env")
		want := []string{"COPY_HOST=10.1.0.7", "PROD_ADDRESS=10.0.0.9", "HEAD_SHA=0123456789abcdef", "MAIN_SHA=" + testBaseCommit, "COPY_MULTIPLE=10"}
		if argAfter(args, "--check-dsn-env") != "COPY_DSN" || !slices.Equal(env, want) {
			t.Errorf("the copy %s's check takes --check-dsn-env %q and --check-env %q, want COPY_DSN and %q", cp.Key, argAfter(args, "--check-dsn-env"), env, want)
		}
		vars := map[string]string{}
		given := checkArgs(args, "--check-arg")
		for k := 0; k+1 < len(given); k += 2 {
			name, v, _ := strings.Cut(given[k+1], "=")
			if given[k] != "-v" {
				t.Errorf("the copy %s's check takes %q, not psql -v NAME=VALUE pairs", cp.Key, given)
				break
			}
			vars[name] = v
		}
		for _, name := range testCheckNames {
			if vars[name] != "3000" {
				t.Errorf("the copy %s's check takes -v %s=%q, want the server build's 3000", cp.Key, name, vars[name])
			}
		}
		if vars["neighbour_prefix"] != "example_neighbour_" || vars["instance_prefix"] != "example-scratch-" || cp.FrozenAt == nil ||
			vars["frozen_at"] != cp.FrozenAt.UTC().Format(time.RFC3339Nano) || len(vars) != 29 {
			t.Errorf("the copy %s's check takes the variables %v, want the 20 depths, T, cap and R of documents and of comments, the two prefixes and its frozen_at %v", cp.Key, vars, cp.FrozenAt)
		}
	}
	if derived == 0 {
		t.Fatalf("the campaign made no derived copy, whose check takes its prepared copy's frozen_at")
	}
}

// An exit 3 whose output names no input the campaign passed, as the check would name it, is the
// check's own error stop, not the campaign's fault: psql stopped on an error, or a refusal of a name
// in the other check's form. No result, its lines posted for the check's owner, one rerun on its host.
func TestCampaignRerunsAnExitThreeThatRefusedNoInputItPassed(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		goTest        bool
	}{
		{"psql's error stop", "recall-error-stop", false},
		{"psql's error stop once its readings began", "recall-error-after-readings", false},
		{"the command's refusal of a name it was not passed", "recall-refused-unpassed", false},
		{"the Go test's refusal of a name it was not passed", "recall-refused-unpassed", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {c.outcome}}
			tc := newTestCampaign(t, outcomes)
			if c.goTest {
				tc = newTestGoTestCampaign(t, outcomes, testGoTestServer)
			}
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || strings.Contains(rc.Attempts[0].Failure, "a fault of the campaign's inputs") ||
				!strings.Contains(tc.out.String(), "post its E and ERROR lines (post in "+rc.Attempts[0].Record+") for the check's owner") || rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want no result posted for the check's owner, then one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// A server-code fix, under the command or under the Go test, is a new server commit: -resume takes it
// beside the fix, at depths that raise nothing; the dump ends, the fixed copy's runs leave the hold and
// go to the next dump, counting toward no stop, and every run goes again at the new commit, as after a
// raise, the runs at the old commit no longer counted: each shape's first run is judged again there,
// and the Go test is built at it.
func TestCampaignTakesAServerCodeFixAsANewServerCommit(t *testing.T) {
	for _, goTest := range []bool{false, true} {
		t.Run(map[bool]string{false: "the command", true: "the Go test"}[goTest], func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {"recall-invalid"}}
			tc, head := newTestCampaign(t, outcomes), "fedcba9876543210"
			if goTest {
				tc, head = newTestGoTestCampaign(t, outcomes, testGoTestServer), "fedcba9876543210fedcba9876543210fedcba98"
			}
			_ = tc.run(tc.start...)
			cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
			key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
			tc.tools.depths[head] = 3000
			newHead := []string{"-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-fix" + testDigest}
			if err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/x"}, newHead...)...); err == nil {
				t.Errorf("a server-code fix of no copy of the campaign was taken")
			}
			var exit exitStatusError
			err := tc.run(append([]string{"-state", tc.state, "-resume", "-recall-fix", key + "=dispatch://example/comment/graph-build-fix"}, newHead...)...)
			st := tc.stateNow()
			rc := copyOfState(st, 1, tableCopyPrepared).Recall
			switch {
			case !errors.As(err, &exit) || exit.status != campaignExitNextDump || st.Config.ServerCommit != head || st.Dumps[0].Done == "":
				t.Fatalf("the server-code fix ended with %v, server commit %s and dump 1 done %q, want the dump ended and the next at %s; it printed:\n%s",
					err, st.Config.ServerCommit, st.Dumps[0].Done, head, &tc.out)
			case rc.File != "" || rc.Held != "" || rc.HostLost == "":
				t.Errorf("the fixed copy's check is %+v, want its runs moved to the next dump, no longer held", rc)
			}
			if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"@"+stampUTC(testCampaignSnapshot)) ||
				slices.ContainsFunc(last, func(a string) bool { return strings.HasPrefix(a, cp.Instance+"=") }) {
				t.Errorf("the last shapes-report took %v, want the fixed copy's runs moved with -host-lost and its invalid record gone", last)
			}
			snapshot := tc.clock.now().Truncate(time.Second)
			err = tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
				"-dump-snapshot", snapshot.Format(time.RFC3339))
			st = tc.stateNow()
			if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head {
				t.Fatalf("the next dump is %+v, want it at the fix's server commit %s; the campaign ended with %v and printed:\n%s", st.Dumps, head, err, &tc.out)
			}
			for _, cp := range st.Dumps[1].Copies {
				rc := cp.Recall
				if rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head {
					t.Errorf("dump 2's copy %s's check is %+v, want one that passed at %s", cp.Key, cp.Recall, head)
					continue
				}
				if args := tc.cluster.jobs[rc.Attempts[0].Job].args; goTest && (argAfter(args, "--check-commit") != head || !strings.Contains(argAfter(args, "--check-binary"), head)) {
					t.Errorf("dump 2's copy %s's Go test ran %q at %q, want it built and run at the fix's commit %s", cp.Key, argAfter(args, "--check-binary"), argAfter(args, "--check-commit"), head)
				}
			}
			for _, shape := range cp.Shapes {
				if !slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool {
					return j.Role == campaignRoleShape && j.Dump == 2 && j.Shape == shape && j.Kind == shapeKindFirst && j.Judged
				}) {
					t.Errorf("no first run of %s, which the fixed copy serves, was judged on dump 2, at the fix's server commit", shape)
				}
			}
			if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
				t.Errorf("the campaign at the fix's server commit ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
			}
		})
	}
}

// A ruling acts at once: -resume with it runs shapes-report again with it before anything else, so
// what follows, the next dump's first wave among it, is decided from a report that reads it.
func TestCampaignTakesARulingIntoTheReportAtOnce(t *testing.T) {
	tc := testHeldCampaign(t, nil)
	before := len(tc.tools.reports)
	const ruling = "large-48=first:dispatch://example/comment/held-first"
	if err := tc.run("-state", tc.state, "-resume", "-held-ruling", ruling); !testInputTaken(err) {
		t.Fatalf("-resume -held-ruling %s ended with %v; it printed:\n%s", ruling, err, &tc.out)
	}
	if len(tc.tools.reports) == before || !slices.Contains(tc.tools.reports[before], ruling) {
		t.Errorf("after the ruling shapes-report ran %v, want it run at once with -held-ruling %s", tc.tools.reports[before:], ruling)
	}
}

// Item 2's bound is the campaign's input: each run at the head's build is given it as
// --after-hour-bound, the base's control is not, the state records it, and each wave is planned with
// it and the dry run's collection and restart times before step 3. The result posts, for each run,
// item 1's count each second, item 2's counts or that it was lost or did not run and why, and
// item 4's kept lines with each pod's coverage, the base's control's item 2 and 4 as never run;
// none of it decides a verdict.
func TestCampaignGivesItemTwosBoundToEachRunAtTheHeadsBuildAndPostsWhatItShipped(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"after-hour-lost"}, "n4-48/first": {"no-after-hour"}})
	tc.start = append(tc.start, "-after-hour-bound", "15m")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	if time.Duration(st.Config.AfterHourBound) != 15*time.Minute || time.Duration(st.Config.AfterHourCollection) != 5*time.Minute ||
		time.Duration(st.Config.AfterHourRestart) != 3*time.Minute {
		t.Errorf("the state records item 2's bound %v, collection %v and restart %v, want 15m, 5m and 3m", st.Config.AfterHourBound, st.Config.AfterHourCollection, st.Config.AfterHourRestart)
	}
	controls, heads := 0, 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || tc.cluster.jobs[j.Name] == nil {
			continue
		}
		got, want := argAfter(tc.cluster.jobs[j.Name].args, "--after-hour-bound"), "900s"
		if j.Kind == shapeKindControl {
			controls++
			want = ""
		} else {
			heads++
		}
		if got != want {
			t.Errorf("%s's %s run was given --after-hour-bound %q, want %q", j.Shape, j.Kind, got, want)
		}
	}
	if controls == 0 || heads == 0 {
		t.Fatalf("the campaign made %d runs at the head's build and %d controls, want some of each", heads, controls)
	}
	for _, args := range tc.tools.plans {
		if got := argAfter(args, "-after-hour"); got != "23m0s" {
			t.Errorf("campaign-plan was given -after-hour %q, want 23m0s: the bound and the dry run's collection and restart", got)
		}
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	result := string(b)
	for _, want := range []string{"search_items_queue 0 at", "drained 240 s after the first ready pod", "search_term_queue 3 at",
		"the pass that started 580 s after the first restarted pod started", "item 2 lost: " + testAfterHourLost,
		"item 2 lost: the run shipped no " + afterHourFile, "the base's control runs no item 2 and keeps no line",
		"2400 lines (360000 bytes, 41000 gzipped)", "after_hour dispatch-7c4f-x1: a gap from", "the planned restart at",
		"1 write taken after a restart", "3 seconds counted, the largest 48, 1 missed"} {
		if !strings.Contains(result, want) {
			t.Errorf("%s posts no %q:\n%s", campaignResultFile, want, result)
		}
	}
}

// A dry run fails where item 2 of a run at the head's build marked a count at its bound, naming the
// run and the mark, and posts, for each run whose item 2 ran, the times the counted campaign plans
// with: the collection, the scale-down, the restart, the drain, the pass and how long the pass
// waited after the first restarted pod started. With no mark it goes on.
func TestCampaignDryRunFailsOnAMarkAtItemTwosBound(t *testing.T) {
	clean := newTestCampaign(t, nil)
	if err := clean.run(testDryRunStart(clean.start)...); err != nil {
		t.Fatalf("the dry run with no mark ended with %v; it printed:\n%s", err, &clean.out)
	}
	for _, want := range []string{"collection 300 s", "scale-down 60 s", "restart 150 s", "drain 240 s", "pass 60 s",
		"the related-terms pass waited 580 s after the first restarted pod started"} {
		if !strings.Contains(clean.out.String(), want) {
			t.Errorf("the dry run posts no %q; it printed:\n%s", want, &clean.out)
		}
	}
	marked := newTestCampaign(t, map[string][]string{"prod-32/first": {"after-hour-mark"}})
	err := marked.run(testDryRunStart(marked.start)...)
	if err == nil || !strings.Contains(err.Error(), "search_items_queue "+afterHourMarkNotDrained) || !strings.Contains(err.Error(), "prod-32") {
		t.Fatalf("the dry run whose prod-32 run marked search_items_queue at item 2's bound ended with %v, want it to fail naming the run and the mark; it printed:\n%s", err, &marked.out)
	}
}

// The campaign reads the catalog snapshot pair from -catalog-store with the issue pod's own Google
// identity: it lists the store's snapshots/ and downloads them from the newest backwards, skipping a
// failed and a partial one, until it holds the newest usable one and the newest usable one 50 to 70
// minutes before it, reads none older, ignores objects outside snapshots/, and keeps only the
// pair's two files, byte for byte, in its state's inputs/catalog-snapshots, recording the store
// and each snapshot's time, completeness and hash, and the snapshots it skipped with why.
func TestCampaignReadsTheCatalogPairFromTheStore(t *testing.T) {
	tc := newTestCampaign(t, nil)
	failedAt, partialAt, oldestAt := testCatalogNewer.Add(10*time.Minute), testCatalogNewer.Add(-20*time.Minute), testCatalogNewer.Add(-2*time.Hour)
	failed := testCatalogSnapshotAt(failedAt, 50)
	failed.Complete = false
	partial := testCatalogSnapshotAt(partialAt, 30)
	partial.Databases[2] = catalogSnapshotDatabase{Name: "legion_infra", State: catalogStateMissed, Reason: "statement_timeout"}
	tc.store.put(t, "catalog/", append(testCatalogPair(), failed, partial, testCatalogSnapshotAt(oldestAt, 5))...)
	tc.store.objects["catalog/notes.json"] = []byte("{}")
	tc.store.objects["catalog/snapshots/old/2026-12-21T00:00:00Z.json"] = []byte("{}")
	tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	object := func(at time.Time) string { return "catalog/snapshots/" + catalogTestFileName(at) }
	if got, want := tc.store.downloaded(), []string{object(failedAt), object(testCatalogNewer), object(partialAt), object(testCatalogOlder)}; !slices.Equal(got, want) {
		t.Errorf("the campaign downloaded %v, want %v: from the newest backwards until the pair is read, and none older", got, want)
	}
	for _, bearer := range tc.store.bearers {
		if bearer != "Bearer "+cloudsqlTestToken {
			t.Errorf("a read of the store carried %q, not the pod's own token", bearer)
		}
	}
	p, dir := tc.stateNow().CatalogPair, filepath.Join(tc.state, "inputs", "catalog-snapshots")
	if p == nil || p.Source != "gs://example-bucket/catalog" || p.Dir != dir || len(p.Snapshots) != 2 {
		t.Fatalf("the state keeps the pair %+v, want the store's two snapshots kept in %s", p, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("%s holds %v (%v), want the pair's two files alone", dir, entries, err)
	}
	for i, at := range []time.Time{testCatalogNewer, testCatalogOlder} {
		b, err := os.ReadFile(filepath.Join(dir, catalogTestFileName(at)))
		if err != nil || string(b) != string(tc.store.objects[object(at)]) {
			t.Errorf("the kept %s is %q (%v), want the store's bytes", catalogTestFileName(at), b, err)
		}
		got, sum := p.Snapshots[i], tc.store.sha256(object(at))
		if got.Role != []string{"newer", "older"}[i] || !got.StartedAt.Equal(at) || !got.Complete || got.SHA256 != sum {
			t.Errorf("the state keeps snapshot %+v, want the %s one started %s, complete, sha256 %s", got, []string{"newer", "older"}[i], at, sum)
		}
	}
	for _, skipped := range []string{catalogTestFileName(failedAt) + ": not complete", catalogTestFileName(partialAt) + ": legion_infra missed (statement_timeout)"} {
		if !strings.Contains(p.Chosen, skipped) {
			t.Errorf("the state's choice %q does not name %q", p.Chosen, skipped)
		}
	}
}

// A counted campaign whose store or directory holds no usable pair, or a pair whose older snapshot
// was taken more than 7 days before it starts, makes nothing and keeps no state: it posts what the
// store or directory holds for this issue's architect, each snapshot it skipped with why.
func TestCampaignStartsNoCountedWaveWithoutAUsablePair(t *testing.T) {
	failed := testCatalogSnapshotAt(testCatalogNewer, 40)
	failed.Complete = false
	partial := testCatalogSnapshotAt(testCatalogOlder, 10)
	partial.Databases[2] = catalogSnapshotDatabase{Name: "legion_infra", State: catalogStateMissed, Reason: "statement_timeout"}
	agedAt := testCampaignSnapshot.Add(time.Hour - 7*24*time.Hour + 30*time.Minute)
	agedOlderAt := agedAt.Add(-time.Hour)
	store := func(tc *testCampaign) {
		tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	}
	for _, c := range []struct {
		name   string
		change func(*testCampaign)
		says   []string
	}{
		{"a directory of a failed and a partial snapshot", func(tc *testCampaign) {
			tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = writeCatalogTestSnapshots(t, "", failed, partial)
		}, []string{"no usable catalog snapshot", catalogTestFileName(testCatalogNewer) + ": not complete", catalogTestFileName(testCatalogOlder) + ": legion_infra missed (statement_timeout)"}},
		{"an empty store", store, []string{"gs://example-bucket/catalog", "holds no catalog snapshot"}},
		{"a store with none 50 to 70 minutes before its newest usable snapshot", func(tc *testCampaign) {
			tc.store.put(t, "catalog/", testCatalogSnapshotAt(testCatalogNewer, 40), testCatalogSnapshotAt(testCatalogNewer.Add(-2*time.Hour), 10))
			store(tc)
		}, []string{"gs://example-bucket/catalog", "50 to 70 minutes before"}},
		{"a pair whose older snapshot is 7 days and a second old", func(tc *testCampaign) {
			tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = writeCatalogTestSnapshots(t, "", testCatalogSnapshotAt(agedAt, 40), testCatalogSnapshotAt(agedOlderAt, 10))
		}, []string{catalogTestFileName(agedOlderAt), "more than 7 days"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			c.change(tc)
			err := tc.run(tc.start...)
			if err == nil || len(tc.cluster.creates) != 0 {
				t.Fatalf("the campaign ended with %v and made %v, want a refusal and nothing made; it printed:\n%s", err, tc.cluster.creates, &tc.out)
			}
			line := ""
			for l := range strings.Lines(tc.out.String()) {
				if strings.Contains(l, "FOR INFRA-9502'S ARCHITECT:") {
					line = l
				}
			}
			for _, want := range c.says {
				if !strings.Contains(line, want) {
					t.Errorf("the line for this issue's architect %q does not say %q; it printed:\n%s", line, want, &tc.out)
				}
			}
			if _, err := os.Stat(filepath.Join(tc.state, campaignStateFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused campaign kept a state (%v)", err)
			}
		})
	}
}

// A dry run whose directory holds no usable pair runs on the profile's seed sizes: it keeps no
// snapshot, gives neighbour-schema none, and its result says it runs on seed sizes and why; a dry
// run with a usable pair keeps it and builds the neighbour schema from it.
func TestCampaignDryRunWithNoUsablePairRunsOnSeedSizes(t *testing.T) {
	tc := newTestCampaign(t, nil)
	failed := testCatalogSnapshotAt(testCatalogNewer, 40)
	failed.Complete = false
	dir := writeCatalogTestSnapshots(t, "", failed)
	tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = dir
	writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), testNeighbourProfile(nil, nil))
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run with no usable pair ended with %v; it printed:\n%s", err, &tc.out)
	}
	if p := tc.stateNow().CatalogPair; p == nil || p.Source != dir || len(p.Snapshots) != 0 || !strings.Contains(p.None, catalogTestFileName(testCatalogNewer)+": not complete") {
		t.Errorf("the state keeps the pair %+v, want none kept from %s, said why", p, dir)
	}
	if _, err := os.Stat(filepath.Join(tc.state, "inputs", "catalog-snapshots")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run with no usable pair kept snapshots (%v)", err)
	}
	if len(tc.tools.schemas) != 1 || slices.Contains(tc.tools.schemas[0], "-catalog-snapshots") {
		t.Errorf("neighbour-schema ran as %v, want it once with no snapshots", tc.tools.schemas)
	}
	if result := testCampaignResult(t, tc); !strings.Contains(result, "The dry run runs on the neighbour profile's seed sizes") || !strings.Contains(result, catalogTestFileName(testCatalogNewer)+": not complete") {
		t.Errorf("the result does not say the dry run runs on seed sizes and why:\n%s", result)
	}
	withPair := newTestCampaign(t, nil)
	if err := withPair.run(testDryRunStart(withPair.start)...); err != nil {
		t.Fatalf("the dry run with a usable pair ended with %v; it printed:\n%s", err, &withPair.out)
	}
	kept := filepath.Join(withPair.state, "inputs", "catalog-snapshots")
	if p := withPair.stateNow().CatalogPair; p == nil || p.Dir != kept || len(p.Snapshots) != 2 || len(withPair.tools.schemas) != 1 ||
		argAfter(withPair.tools.schemas[0], "-catalog-snapshots") != kept {
		t.Errorf("the dry run with a usable pair keeps %+v and ran neighbour-schema as %v, want the pair kept in %s and given to it", p, withPair.tools.schemas, kept)
	}
}

// -neighbour-profile must be made from the pair the campaign holds: a profile that records another
// pair is refused naming both, as is one made from seed sizes while a usable pair exists, and a dry
// run with no usable pair refuses a profile that records one; each says to make it again.
func TestCampaignRefusesAProfileMadeFromAnotherPair(t *testing.T) {
	other := &neighbourSnapshotRef{StartedAt: testCatalogNewer.Add(-3 * time.Hour), SHA256: strings.Repeat("e", 64)}
	for _, c := range []struct {
		name    string
		profile func(older, newer *neighbourSnapshotRef) neighbourProfile
		dryRun  bool
		noPair  bool
		names   func(older, newer *neighbourSnapshotRef) []string
	}{
		{"another pair", func(older, _ *neighbourSnapshotRef) neighbourProfile { return testNeighbourProfile(older, other) }, false, false,
			func(older, newer *neighbourSnapshotRef) []string {
				return []string{other.SHA256, older.SHA256, newer.SHA256, "neighbour-profile"}
			}},
		{"seed sizes beside a usable pair", func(_, _ *neighbourSnapshotRef) neighbourProfile { return testNeighbourProfile(nil, nil) }, false, false,
			func(older, newer *neighbourSnapshotRef) []string {
				return []string{"seed sizes", older.SHA256, newer.SHA256}
			}},
		{"a pair in a dry run with none", testNeighbourProfile, true, true,
			func(_, newer *neighbourSnapshotRef) []string {
				return []string{newer.SHA256, "no usable catalog snapshot"}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			older, newer := testCatalogPairRefs(t, argAfter(tc.start, "-catalog-snapshots"))
			writeTestNeighbourProfile(t, argAfter(tc.start, "-neighbour-profile"), c.profile(older, newer))
			if c.noPair {
				tc.start[slices.Index(tc.start, "-catalog-snapshots")+1] = t.TempDir()
			}
			start := tc.start
			if c.dryRun {
				start = testDryRunStart(start)
			}
			err := tc.run(start...)
			for _, want := range c.names(older, newer) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the campaign ended with %v, want a refusal naming %s", err, want)
				}
			}
			if len(tc.cluster.creates) != 0 {
				t.Errorf("the refused campaign made %v", tc.cluster.creates)
			}
		})
	}
}

// A counted campaign refuses a profile in which a database's sizes are the dry run's seed sizes,
// naming each such database with the newer snapshot's reason for this issue's architect, since
// nothing sizes it; a dry run takes that profile.
func TestCampaignRefusesACountedProfileThatSizesADatabaseFromSeeds(t *testing.T) {
	counted := newTestCampaign(t, nil)
	p := testNeighbourProfile(testCatalogPairRefs(t, argAfter(counted.start, "-catalog-snapshots")))
	ledger := slices.IndexFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == "ledger" })
	p.Databases[ledger].Source, p.Databases[ledger].Load, p.Databases[ledger].SizeSource, p.Databases[ledger].IdleSeries = neighbourSourceFitted, true, neighbourSizeSeed, nil
	writeTestNeighbourProfile(t, argAfter(counted.start, "-neighbour-profile"), p)
	err := counted.run(counted.start...)
	if err == nil || len(counted.cluster.creates) != 0 || !strings.Contains(err.Error(), "ledger") {
		t.Fatalf("the counted campaign ended with %v and made %v, want a refusal naming ledger", err, counted.cluster.creates)
	}
	if out := counted.out.String(); !strings.Contains(out, "FOR INFRA-9502'S ARCHITECT:") || !strings.Contains(out, "ledger (not readable in the newer catalog snapshot: no_connect)") {
		t.Errorf("the campaign did not post ledger and its reason for this issue's architect; it printed:\n%s", out)
	}
	dry := newTestCampaign(t, nil)
	writeTestNeighbourProfile(t, argAfter(dry.start, "-neighbour-profile"), p)
	if err := dry.run(testDryRunStart(dry.start)...); err != nil {
		t.Fatalf("the dry run on a profile with a seed size ended with %v; it printed:\n%s", err, &dry.out)
	}
}

// The pair stays in the campaign's state: no Job takes a file of it, the store or a credential;
// neighbour-schema builds the neighbour schema in the pod from the kept pair (-catalog-snapshots
// the state's directory), which the prepared copy's prepare Job alone takes; no shape Job names the
// pair or that schema; and the files the result and post-database.md name to attach are neither.
func TestCampaignKeepsThePairOutOfEveryJobAndTheFilesToAttach(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.store.put(t, "catalog/", testCatalogPair()...)
	tc.start = append(dropFlags(tc.start, "-catalog-snapshots"), "-catalog-store", "gs://example-bucket/catalog")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	kept := filepath.Join(tc.state, "inputs", "catalog-snapshots")
	if len(tc.tools.schemas) != 1 || argAfter(tc.tools.schemas[0], "-catalog-snapshots") != kept {
		t.Errorf("neighbour-schema ran as %v, want it once on the pair kept in %s", tc.tools.schemas, kept)
	}
	pairText := []string{kept, "gs://", "example-bucket", cloudsqlTestToken, catalogTestFileName(testCatalogNewer), catalogTestFileName(testCatalogOlder), testCatalogColumn, testCatalogIndex, testCatalogConstraint}
	schemaTaken := false
	for name, j := range tc.cluster.jobs {
		for _, a := range j.args {
			for _, text := range pairText {
				if strings.Contains(a, text) {
					t.Errorf("the Job %s takes %q, which names %q", name, a, text)
				}
			}
			if j.role == campaignRoleShape && strings.Contains(a, "neighbour-schema") {
				t.Errorf("the shape Job %s takes %q, the neighbour schema built from the pair", name, a)
			}
		}
		if j.role == campaignRolePrepare && slices.Contains(j.args, "--neighbour-schema") {
			schemaTaken = argAfter(j.args, "--neighbour-schema") == st.NeighbourSchema
		}
	}
	if !schemaTaken || st.NeighbourSchema == "" {
		t.Errorf("no prepare Job takes the neighbour schema %q", st.NeighbourSchema)
	}
	post, err := os.ReadFile(filepath.Join(tc.state, campaignPostDatabase))
	if err != nil {
		t.Fatal(err)
	}
	_, attach, found := strings.Cut(testCampaignResult(t, tc), "## Files to attach")
	if !found {
		t.Fatalf("the result names no files to attach")
	}
	attach, _, _ = strings.Cut(attach, "\n## ")
	for what, text := range map[string]string{"the result's files to attach": attach, campaignPostDatabase: string(post)} {
		for _, name := range append(pairText, st.NeighbourSchema) {
			if strings.Contains(text, name) {
				t.Errorf("%s names %q:\n%s", what, name, text)
			}
		}
	}
}
