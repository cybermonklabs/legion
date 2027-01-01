package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignPlansAPrewarmAsTheScopesBytesOverTheLastStepOneRate(t *testing.T) {
	t.Parallel()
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

func TestCampaignClonesEachCopysRunsAtThatCopysReadyTime(t *testing.T) {
	t.Parallel()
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

func TestCampaignGivesEachFreedPlaceToTheFirstReadyRunInCampaignPlansOrder(t *testing.T) {
	t.Parallel()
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

func TestCampaignCountsEachRunsTwentyFourHoursFromItsCopysReadyTime(t *testing.T) {
	t.Parallel()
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

func TestCampaignJudgesAnAPrimeRunFromTheAPrimeCopysReadyTime(t *testing.T) {
	t.Parallel()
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

func TestCampaignStopsOnACopyWhoseCopyJSONNamesNoReadyTime(t *testing.T) {
	t.Parallel()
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

func TestCampaignTakesOnlyTheCopiesNotYetMadeWithAGonePreparedCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := &campaign{dir: dir, records: testRecordsOf(t, dir, "c1a2c"), out: io.Discard, now: func() time.Time { return testCampaignSnapshot.Add(2 * time.Hour) }, st: &campaignState{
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

func TestCampaignGivesACloneItsOwnCheckOnlyWhereItsSourceHasNoRun(t *testing.T) {
	t.Parallel()
	first := func(shape string) campaignPlannedRun { return campaignPlannedRun{Shape: shape, Kind: shapeKindFirst} }
	control := campaignPlannedRun{Shape: "prod-32", Kind: shapeKindControl}
	running := []*campaignJob{{Name: "c1a2c-d2-w1-r1", Role: campaignRoleShape, Dump: 1, Shape: "prod-32", Kind: shapeKindFirst, State: jobRunning}}
	for _, tc := range []struct {
		name string
		runs []campaignPlannedRun
		jobs []*campaignJob
		own  bool
	}{
		{"the clone's run alone", []campaignPlannedRun{first("n4-48")}, nil, true},
		{"the clone's run beside its source's control", []campaignPlannedRun{first("n4-48"), control}, nil, true},
		{"a run of each", []campaignPlannedRun{first("n4-48"), first("prod-32")}, nil, false},
		{"the clone's run after a run of its source", []campaignPlannedRun{first("n4-48")}, running, false},
	} {
		dir := t.TempDir()
		c := &campaign{dir: dir, records: testRecordsOf(t, dir, "c1a2c"), out: io.Discard, now: func() time.Time { return testCampaignSnapshot },
			st: &campaignState{Jobs: tc.jobs, Config: campaignConfig{OneRecallCheck: true, RecallCommand: "check"}}}
		clone := &campaignCopy{Key: "derive-1", Role: campaignRoleDerive, Shapes: []string{"n4-48"}}
		d := &campaignDump{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Role: campaignRolePrepare, Shapes: []string{"prod-32"}}, clone}}
		c.st.Dumps = []*campaignDump{d}
		c.checkClonesAlone(d, tc.runs)
		if restored := (&campaignCopy{Key: "restore-hyperdisk_balanced", Role: campaignRolePrepare, Shapes: []string{"n4-48"}}); c.checkedCopy(d, restored) != restored {
			t.Errorf("%s: a dump restored onto Hyperdisk is no clone, and its runs are decided by another copy's check", tc.name)
		}
		if checked := c.checkedCopy(d, clone); (checked == clone) != tc.own || c.waitsForHost(d, clone) != tc.own {
			t.Errorf("%s: the clone's runs are decided by the check of %s, and the clone waits for a host of its own: %v; want its own check %v", tc.name, checked.Key, c.waitsForHost(d, clone), tc.own)
		}
	}
}

func TestCampaignMakesNothingOnADumpPastItsCopiesTwentyFourHours(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after time.Duration
		void  bool
		args  []string
	}{{"a restore within them", 24*time.Hour - time.Minute, false, nil}, {"a restore past them", 24*time.Hour + time.Minute, true, nil},
		{"a restore past them of a dump taken with -accept-dump-reason", 6 * 24 * time.Hour, false, []string{"-accept-dump-reason", testOldDumpReason}}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, nil)
			c.clock.at = testCampaignSnapshot.Add(tc.after)
			err := c.run(append(slices.Clone(c.start), tc.args...)...)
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

const testOldDumpReason = "the month's one dump"

func TestCampaignTakesAReasonForItsRunningDumpAndNoOtherDumpOfThatSnapshot(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare })
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced during its prepared copy's build", err)
	}
	snapshot := []string{"-state", tc.state, "-resume", "-dump-prefix", argAfter(tc.start, "-dump-prefix"), "-dump-snapshot", argAfter(tc.start, "-dump-snapshot"), "-accept-dump-reason", testOldDumpReason}
	other := append(slices.Clone(snapshot), "-dump-claim", "one-dump", "-dump-manifest-sha256", strings.Repeat("ab", 32))
	if err := tc.run(other...); err == nil || !strings.Contains(err.Error(), "is another dump of dump 1's snapshot") {
		t.Errorf("a claim's dump of the running dump's snapshot ended with %v, want a refusal", err)
	}
	if got := tc.stateNow().Dumps[0]; got.Claim != "" || got.AcceptReason != "" {
		t.Errorf("the refused dump left the claim %q and the reason %q in the state", got.Claim, got.AcceptReason)
	}
	if err := tc.run(append(snapshot, "-dump-bucket", argAfter(tc.start, "-dump-bucket"))...); err != nil {
		t.Fatalf("the campaign taken up with a reason for its dump ended with %v; it printed:\n%s", err, &tc.out)
	}
	if st := tc.stateNow(); len(st.Dumps) != 1 || st.Dumps[0].AcceptReason != testOldDumpReason {
		t.Errorf("the campaign records %d dumps and the reason %q, want its one dump with the reason %q", len(st.Dumps), st.Dumps[0].AcceptReason, testOldDumpReason)
	}
}

func TestCampaignServesClonesOfACopyWhoseBuildEndsAfterItsDumpsTwentyFourHours(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare && j.Copy == tableCopyPrepared })
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced during its prepared copy's build", err)
	}
	tc.clock.at = tc.clock.at.Add(25 * time.Hour)
	err := tc.run("-state", tc.state, "-resume")
	st := tc.stateNow()
	var exit exitStatusError
	if (err != nil && (!errors.As(err, &exit) || exit.status != campaignExitNextDump)) ||
		len(st.Stops) != 0 || (st.Outcome != nil && st.Outcome.Stopped != "") {
		t.Fatalf("the campaign whose copy started in time and built past 24 hours ended with %v, stops %+v, outcome %+v; it printed:\n%s",
			err, st.Stops, st.Outcome, &tc.out)
	}
	prepared := copyOfState(st, 1, tableCopyPrepared)
	build := tc.cluster.jobs[prepared.Job]
	if prepared.Ready == nil || !prepared.Ready.After(testCampaignSnapshot.Add(24*time.Hour)) || prepared.Dead != "" ||
		build.createdAt.After(testCampaignSnapshot.Add(24*time.Hour)) || prepared.Ready.Sub(build.createdAt) <= 24*time.Hour {
		t.Fatalf("prepared copy %+v, build started %s, want an in-time build lasting more than 24 hours and still serving", prepared, build.createdAt)
	}
	life, parseErr := time.Parse(time.RFC3339, argAfter(build.args, "--delete-after"))
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	served := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 {
			continue
		}
		cp, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape)
		if cp.Key != tableCopyPrepared {
			continue
		}
		clone := tc.cluster.jobs[j.Name]
		if clone == nil {
			t.Fatalf("%s has no clone Job after the prepared copy became ready", j.Shape)
		}
		served++
		if clone.createdAt.Before(*prepared.Ready) || clone.createdAt.Add(time.Duration(st.Config.Clone)).After(life) ||
			j.State == jobLate || argAfter(j.Args, "--start-by") != stampUTC(prepared.Ready.Add(24*time.Hour)) {
			t.Errorf("%s: clone at %s, copy life until %s, state %s, start_by %s, want it served inside the copy's life with 24 hours from its ready time %s",
				j.Shape, clone.createdAt, life, j.State, argAfter(j.Args, "--start-by"), prepared.Ready)
		}
	}
	if served == 0 {
		t.Fatal("the in-time build served no first-wave clone after it became ready past 24 hours")
	}
}

func TestCampaignMovesTheRunsOfADeadCopyAndWaitsOnOneDeadTwice(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails", "job-fails"}})
	var exit exitStatusError
	dies := func(n int, args ...string) error {
		tc.cluster.crashWhen = func(st *campaignState) bool {
			return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare && j.Dump == n })
		}
		if err := tc.run(args...); !errors.Is(err, errFakeCampaignCrash) {
			t.Fatalf("dump %d ended with %v, want the pod replaced at its prepared copy's create; it printed:\n%s", n, err, &tc.out)
		}
		prepared := copyOfState(tc.stateNow(), n, tableCopyPrepared)
		created := tc.cluster.jobs[prepared.Job].createdAt
		steps := []campaignStep{
			{Step: "restore", StartedAt: stampUTC(created), EndedAt: stampUTC(created.Add(time.Hour))},
			{Step: "graph_build", StartedAt: stampUTC(created.Add(time.Hour)), EndedAt: stampUTC(created.Add(time.Duration(n+1) * time.Hour))},
		}
		dir := jobOfName(tc.stateNow(), prepared.Job).Dir
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeIndentedJSON(filepath.Join(dir, "prepare.json"), map[string]any{"steps": steps}); err != nil {
			t.Fatal(err)
		}
		tc.clock.at = tc.clock.at.Add(85 * time.Hour)
		return tc.run("-state", tc.state, "-resume")
	}
	err := dies(1, tc.start...)
	st := tc.stateNow()
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump || copyOfState(st, 1, tableCopyPrepared).Dead == "" || len(st.Stops) != 0 || st.Outcome != nil {
		t.Fatalf("dump 1, whose prepared copy the sweeper deleted before it was ready, ended with %v, the copy %+v, the stops %+v and the outcome %+v, want its runs owed to the next dump and no stop; it printed:\n%s",
			err, copyOfState(st, 1, tableCopyPrepared), st.Stops, st.Outcome, &tc.out)
	}
	next := func(at time.Time) []string {
		return []string{"-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + stampUTC(at) + "/", "-dump-snapshot", stampUTC(at), "-title-check-accept", testTitleColumns}
	}
	second := tc.clock.now().Truncate(time.Second)
	err = dies(2, append([]string{"-state", tc.state, "-resume"}, next(second)...)...)
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || !strings.Contains(err.Error(), "-copy-ruling "+tableCopyPrepared+"@"+stampUTC(second)) {
		t.Fatalf("dump 2, whose prepared copy died again, ended with %v, want it waiting for the architect's ruling on the copy; it printed:\n%s", err, &tc.out)
	}
	st = tc.stateNow()
	for _, d := range st.Dumps {
		cp := copyOfState(st, d.Index, tableCopyPrepared)
		job := jobOfName(st, cp.Job)
		steps, readErr := readCampaignSteps(filepath.Join(job.Dir, "prepare.json"))
		if readErr != nil || len(steps) != 2 {
			t.Fatalf("dump %d's dead copy lost its two recorded steps: %+v (%v)", d.Index, steps, readErr)
		}
		for _, step := range steps {
			if !strings.Contains(err.Error(), step.Step+" "+step.StartedAt+" to "+step.EndedAt) {
				t.Errorf("the dead-copy escalation omits dump %d's recorded step %+v: %v", d.Index, step, err)
			}
		}
	}
	if !strings.Contains(err.Error(), "INFRA-7170") {
		t.Errorf("the copy dead twice waits without identifying INFRA-7170's architect as the destination of its step records: %v", err)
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

func TestCampaignDropsTheHeadroomStepsWhereACopysLifeHasNoRoomForThem(t *testing.T) {
	t.Parallel()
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

func TestCampaignPrewarmSessionsAreAQuarterOfTheDiskOverOneSessionsReads(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestCampaignMakesNoRunWhoseCopyIsReadyTooLate(t *testing.T) {
	t.Parallel()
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
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns)
	previous := ""
	for _, args := range tc.tools.plans[before:] {
		previous = cmp.Or(previous, argAfter(args, "-previous"))
	}
	owed, _, err := readStepFile[campaignReport](previous, "report", "a shapes-report output", false)
	if err != nil || !slices.ContainsFunc(owed.NextDump, func(n campaignOwedEntry) bool { return n.Shape == "n4-48" }) {
		t.Errorf("dump 2's plan took -previous %q holding %+v (%v), want the owed n4-48 run", previous, owed.NextDump, err)
	}
}
