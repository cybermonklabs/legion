package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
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

func TestCampaignClonesAndMovesAtThePollThatReadsThePreparedCopyReady(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{tableCopyAPrime: {"slow"}, "derive-1": {"slow"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	ready := tc.cluster.jobs[copyOfState(st, 1, tableCopyPrepared).Job].endedAt
	moves := 0
	for _, cp := range st.Dumps[0].Copies {
		if cp.Role != campaignRoleDerive {
			continue
		}
		moves++
		if made := tc.cluster.jobs[cp.Job].createdAt; !made.Equal(ready) {
			t.Errorf("the move to Hyperdisk %s was made at %s, want it at the prepared copy's freeze, read at %s", cp.Job, made, ready)
		}
	}
	runs := 0
	for _, j := range st.Jobs {
		if cp, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape); j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 || cp.Key != tableCopyPrepared {
			continue
		}
		runs++
		if made := tc.cluster.jobs[j.Name].createdAt; !made.Equal(ready) {
			t.Errorf("%s's first run was cloned at %s, want it at the prepared copy's ready time, read at %s", j.Shape, made, ready)
		}
	}
	if moves != 1 || runs != 5 {
		t.Errorf("dump 1 made %d moves to Hyperdisk and %d runs of the prepared copy in wave 1, want 1 and 5", moves, runs)
	}
}

func TestCampaignMovesOnlyOnceTheRunsOfThePreparedCopyHaveTheirClones(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.cloneTakes = 20 * time.Minute
	table := testShapeTable()
	alone, n4, cache := testTableShapeAt(table, 2), testTableShapeAt(table, 3), testTableShapeAt(table, 5)
	n4["derive"].(map[string]any)["after_clones"] = true
	table["shapes"] = []any{alone, n4, cache}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var move *fakeCampaignJob
	for _, cp := range st.Dumps[0].Copies {
		if cp.Role == campaignRoleDerive {
			move = tc.cluster.jobs[cp.Job]
		}
	}
	if move == nil || jobOfState(st, "n4-48", shapeKindFirst) == nil {
		t.Fatalf("the campaign made no move, or no run of n4-48 after it: %v", tc.cluster.creates)
	}
	for _, shape := range []string{"alone-32", "ep-32-cache"} {
		first := tc.cluster.jobs[jobOfState(st, shape, shapeKindFirst).Name]
		if cloned := first.createdAt.Add(tc.cluster.cloneTakes); move.createdAt.Before(cloned) {
			t.Errorf("the move was made at %s, want it after %s's clone, which stood at %s", move.createdAt, shape, cloned)
		}
	}
}

func TestCampaignClonesARunWhileTheMoveChangesItsOwnClone(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		logs  map[string]string
		waits time.Duration
	}{
		"the move's log shows its clone": {nil, 20 * time.Minute},
		"the move's log can't be read":   {map[string]string{}, 20*time.Minute + 3*time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.cluster.cloneTakes, tc.cluster.moveSets, tc.cluster.logs = 20*time.Minute, 3*time.Hour, tt.logs
			table := testShapeTable()
			table["shapes"] = []any{testTableShapeAt(table, 2), testTableShapeAt(table, 3)}
			table["ladders"] = map[string]any{"alone": []any{}}
			delete(table, "ladder_disk_limits")
			tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
			tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			var move *fakeCampaignJob
			for _, j := range tc.cluster.jobs {
				if j.role == campaignRoleDerive {
					move = j
				}
			}
			run := jobOfState(tc.stateNow(), "alone-32", shapeKindFirst)
			if move == nil || run == nil {
				t.Fatalf("the campaign made no move or no run of alone-32: %v", tc.cluster.creates)
			}
			free := move.createdAt.Add(tt.waits)
			if at := tc.cluster.jobs[run.Name].createdAt; at.Before(free) || at.After(free.Add(time.Hour)) {
				t.Errorf("alone-32's run was made at %s, want it within the hour after %s, when the copy that the move of %s is made from was free", at, free, move.createdAt)
			}
		})
	}
}

func TestCampaignMovesForARunOnAWordOnlyOnceTheWordCame(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"slow"}})
	table := testShapeTable()
	alone, n4 := testTableShapeAt(table, 2), testTableShapeAt(table, 3)
	n4["on_word"] = true
	n4["dispatch_env"].(map[string]any)[tableVectorArmsEnv] = "off"
	table["shapes"] = []any{alone, n4}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "alone-32")
	made := func(role string) *fakeCampaignJob {
		for _, j := range tc.cluster.jobs {
			if j.role == role && (role == campaignRoleDerive || j.shape == "n4-48" && j.kind == shapeKindFirst) {
				return j
			}
		}
		return nil
	}
	reads, before := 0, false
	tc.cluster.runWord = func() *campaignFirstWord {
		if reads++; reads < 4 {
			return nil
		}
		if reads == 4 {
			before = made(campaignRoleDerive) != nil
		}
		return &campaignFirstWord{Shapes: []string{"n4-48"}, Reference: "the architect's word"}
	}
	// A slow run makes no pause for its copy's recall check, so its dump can end with that run owed to the next one.
	var exit exitStatusError
	if err := tc.run(tc.start...); err != nil && (!errors.As(err, &exit) || exit.status != campaignExitNextDump) {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if before {
		t.Error("the move was made before the word")
	}
	run := made(campaignRoleShape)
	if made(campaignRoleDerive) == nil || run == nil {
		t.Fatalf("after the word the campaign made %v, want the move and n4-48's run", tc.cluster.creates)
	}
	if !slices.Contains(run.args, tableVectorArmsEnv+"=off") {
		t.Errorf("n4-48's run takes %v, want the arms off as its table row says", run.args)
	}
}

func TestCampaignStartsTheRunsThatAWordNamesWhileTheFirstRunsGoOn(t *testing.T) {
	t.Parallel()
	slow := []string{"slow"}
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": slow, "n4-48/first": slow})
	table := testShapeTable()
	alone, n4, cache := testTableShapeAt(table, 2), testTableShapeAt(table, 3), testTableShapeAt(table, 5)
	cache["on_word"] = true
	table["shapes"] = []any{alone, n4, cache}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	runOf := func(shape string, kind shapeRunKind) *fakeCampaignJob {
		for _, j := range tc.cluster.jobs {
			if j.role == campaignRoleShape && j.shape == shape && j.kind == kind {
				return j
			}
		}
		return nil
	}
	reads := 0
	tc.cluster.runWord = func() *campaignFirstWord {
		if runOf("alone-32", shapeKindFirst) == nil {
			return nil
		}
		if reads++; reads == 3 && runOf("ep-32-cache", shapeKindFirst) != nil {
			t.Errorf("the run that waits for a word was made before the word")
		}
		if reads <= 3 {
			return nil
		}
		return &campaignFirstWord{Shapes: []string{"alone-32", "ep-32-cache"}, Reference: "the architect's word"}
	}
	// A slow run makes no pause for its copy's recall check, so its dump can end with that run owed to the next one.
	var exit exitStatusError
	if err := tc.run(tc.start...); err != nil && (!errors.As(err, &exit) || exit.status != campaignExitNextDump) {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	first := runOf("alone-32", shapeKindFirst)
	for shape, kind := range map[string]shapeRunKind{"alone-32": shapeKindSecond, "ep-32-cache": shapeKindFirst} {
		if j := runOf(shape, kind); j == nil || !j.createdAt.Before(first.endedAt) {
			t.Errorf("the word brought no %s run of %s before alone-32's first run ended at %s: %+v", kind, shape, first.endedAt, j)
		}
	}
	seen := map[string]int{}
	for _, j := range tc.stateNow().Jobs {
		if seen[j.Shape+"/"+string(j.Kind)]++; j.Role == campaignRoleShape && seen[j.Shape+"/"+string(j.Kind)] > 1 {
			t.Errorf("%s's %s run was made more than once for one word", j.Shape, j.Kind)
		}
	}
}

func TestCampaignStartsTheSecondRunOfAShapeThatAWordStarted(t *testing.T) {
	t.Parallel()
	slow := []string{"slow"}
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": slow, "n4-48/first": slow, "ep-32-cache/first": slow})
	table := testShapeTable()
	alone, n4, cache := testTableShapeAt(table, 2), testTableShapeAt(table, 3), testTableShapeAt(table, 5)
	cache["on_word"] = true
	table["shapes"] = []any{alone, n4, cache}
	table["ladders"] = map[string]any{"alone": []any{}}
	delete(table, "ladder_disk_limits")
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.start = append(dropFlags(tc.start, "-dry-run-shared", "-neighbour-schema-args"), "-first-wave-waits", "n4-48")
	runsOf := func(kind shapeRunKind) (runs []*fakeCampaignJob) {
		for _, j := range tc.cluster.jobs {
			if j.role == campaignRoleShape && j.shape == "ep-32-cache" && j.kind == kind {
				runs = append(runs, j)
			}
		}
		return runs
	}
	reads, early := 0, false
	tc.cluster.runWord = func() *campaignFirstWord {
		word := &campaignFirstWord{Shapes: []string{"ep-32-cache"}, Reference: "the architect's word"}
		if len(runsOf(shapeKindFirst)) == 0 {
			return word
		}
		if reads++; reads <= 3 {
			early = early || len(runsOf(shapeKindSecond)) > 0
			return word
		}
		word.Shapes = []string{"ep-32-cache", "ep-32-cache", "ep-32-cache"}
		return word
	}
	// A slow run makes no pause for its copy's recall check, so its dump can end with that run owed to the next one.
	var exit exitStatusError
	if err := tc.run(tc.start...); err != nil && (!errors.As(err, &exit) || exit.status != campaignExitNextDump) {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if early {
		t.Error("the second run was made on the word for the first one")
	}
	first, second := runsOf(shapeKindFirst), runsOf(shapeKindSecond)
	if len(first) != 1 || len(second) != 1 || !second[0].createdAt.Before(first[0].endedAt) {
		t.Errorf("the words brought %d first and %d second runs of ep-32-cache, want one of each, the second made while the first went on; it printed:\n%s", len(first), len(second), &tc.out)
	}
}

func TestCampaignStartsTheSharedCasesSecondRunAndControlsWhileAWaveRunIsInStepFour(t *testing.T) {
	t.Parallel()
	long := []string{"last-ends-after-measured"}
	tc := newTestCampaign(t, map[string][]string{"large-48/first": long, "shared-64/first": long})
	during := map[shapeRunKind]bool{}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		j := tc.cluster.jobs[name]
		if j.role != campaignRoleShape || j.shape != "prod-32" || j.kind == shapeKindFirst {
			return
		}
		during[j.kind] = slices.ContainsFunc(slices.Collect(maps.Values(tc.cluster.jobs)), func(o *fakeCampaignJob) bool {
			return o.role == campaignRoleShape && argAfter(o.args, "--wave") == "1" && o.measured() && !o.ended &&
				(o.resumed || !slices.Contains(o.args, "--pause-after-measured"))
		})
	}}
	err := tc.runOn(kube, tc.tools, tc.start...)
	for _, k := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
		if in, made := during[k]; !made || !in {
			t.Errorf("prod-32's %s run was made %t, while a run of wave 1 was in its later steps %t; want it made while one was (the campaign ended with %v); it printed:\n%s",
				k, made, in, err, &tc.out)
		}
	}
}

func TestCampaignGivesEachJobADeadlineThatOutlastsItsInstance(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its first run's create; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	deadlines := map[string]time.Duration{campaignRolePrepare: 85 * time.Hour, campaignRoleShape: time.Duration(st.Config.JobDeadline)}
	names := map[string]string{}
	roles := map[string]bool{}
	for name, j := range tc.cluster.jobs {
		after, err := time.Parse(time.RFC3339, argAfter(j.args, "--delete-after"))
		if err != nil {
			continue
		}
		roles[j.role], names[j.role] = true, name
		deadline := cmp.Or(deadlines[j.role], time.Duration(st.Config.JobDeadline))
		if !j.createdAt.Add(deadline).After(after) {
			t.Errorf("the %s Job %s, made at %s, takes the deadline %s, which ends before its instance's --delete-after %s", j.role, name, j.createdAt, deadline, after)
		}
	}
	if !roles[campaignRolePrepare] || !roles[campaignRoleShape] {
		t.Fatalf("the campaign made Jobs of the roles %v, want a copy's and a run's", roles)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "cluster.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\nprintf '%s\\n' \"$LOADTEST_CLUSTER_LOADGEN\" \"$@\" >\"$0.args\"\nwhile [ $# -gt 0 ] && [ \"$1\" != --name ]; do shift; done\necho \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cfg := st.Config
	cfg.ClusterSh = script
	for role, deadline := range deadlines {
		run := names[role]
		after, err := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[run].args, "--delete-after"))
		if err != nil {
			t.Fatal(err)
		}
		announcement := "end-run: deletes what is left of " + run + "'s run at " + stampUTC(after.Add(20*time.Minute))
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/bash\ncase \" $* \" in\n*jsonpath*) echo 1 ;;\n*' logs '*) printf '%s\\n' "+strconv.Quote(announcement)+" ;;\n*' --ignore-not-found '*) exit 0 ;;\n*) echo 'Error from server (NotFound): jobs.batch not found' >&2; exit 1 ;;\nesac\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := (kubeCampaignCluster{cfg: cfg, dir: dir}).Create(context.Background(), run, tc.cluster.jobs[run].args, tc.cluster.jobs[run].logRun); err != nil {
			t.Fatal(err)
		}
		if given, err := os.ReadFile(script + ".args"); err != nil || !strings.Contains(string(given), "--active-deadline-seconds\n"+strconv.FormatInt(int64(deadline.Seconds()), 10)+"\n") {
			t.Errorf("for the %s, cluster.sh run-job was given %q (%v), want the deadline %s as --active-deadline-seconds", role, given, err, deadline)
		} else if !strings.HasPrefix(string(given), cfg.HarnessLoadgen+"\n") {
			t.Errorf("for the %s, cluster.sh run-job was given the loadgen %q, want the campaign's %q, which filters the samples that a Job carries", role, given, cfg.HarnessLoadgen)
		}
	}
	short := newTestCampaign(t, nil)
	short.start = append(short.start, "-job-deadline", (campaignDeleteAfter - time.Hour).String())
	if err := short.run(short.start...); err == nil || !strings.Contains(err.Error(), "-job-deadline") || len(short.cluster.creates) != 0 {
		t.Errorf("a campaign with -job-deadline %s, shorter than an instance's life, ended with %v and made %v, want it refused naming -job-deadline before any create",
			campaignDeleteAfter-time.Hour, err, short.cluster.creates)
	}
}

// A cap on what a copy or a run costs is kept by the life of its instance.
func TestCampaignGivesCopiesAndRunsTheLivesItIsGiven(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
	}
	if err := tc.run(append(tc.start, "-copy-life", "11h", "-run-life", "20h", "-job-deadline", "21h")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its first run's create; it printed:\n%s", err, &tc.out)
	}
	lives := map[string]time.Duration{}
	for name, j := range tc.cluster.jobs {
		after, err := time.Parse(time.RFC3339, argAfter(j.args, "--delete-after"))
		if err != nil {
			continue
		}
		life := after.Sub(j.createdAt).Round(time.Minute)
		if before, ok := lives[j.role]; ok && before != life {
			t.Errorf("the %s Job %s has the life %s and another one %s", j.role, name, life, before)
		}
		lives[j.role] = life
	}
	if lives[campaignRolePrepare] != 11*time.Hour || lives[campaignRoleShape] != 20*time.Hour {
		t.Errorf("the instances' lives by role are %v, want a copy's 11h and a run's 20h", lives)
	}
	for _, bad := range []struct {
		args []string
		want string
	}{
		{[]string{"-run-life", "3h", "-job-deadline", "36h"}, "the run life 3h0m0s"},
		{[]string{"-copy-life", "192h"}, "-copy-life 192h0m0s"},
		{[]string{"-run-life", "20h", "-copy-life", "11h", "-job-deadline", "19h"}, "-job-deadline 19h0m0s"},
	} {
		tc := newTestCampaign(t, nil)
		if err := tc.run(append(tc.start, bad.args...)...); err == nil || !strings.Contains(err.Error(), bad.want) || len(tc.cluster.creates) != 0 {
			t.Errorf("a campaign with %q ended with %v and made %v, want it refused naming %q before any create", bad.args, err, tc.cluster.creates, bad.want)
		}
	}
}

func TestCampaignKeepsAndPricesTheOneTimesClonesOwnLife(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
	}
	if err := tc.run(append(tc.start, "-copy-life", "6h", "-m1-life", "1h")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign with -m1-life 1h ended with %v, want its first run's create", err)
	}
	st := tc.stateNow()
	b, err := json.Marshal(st.Config)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil || cfg["m1_life"] != "1h0m0s" {
		t.Errorf("state keeps m1_life %v (%v), want 1h0m0s", cfg["m1_life"], err)
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRolePrepare && argAfter(j.Args, "--m1-life") != "60m" {
			t.Errorf("prepare takes --m1-life %q, want 60m", argAfter(j.Args, "--m1-life"))
		}
		if want := map[string]string{campaignRolePrepare: "db-custom-2-7680"}[j.Role]; argAfter(j.Args, "--ready-tier") != want {
			t.Errorf("the %s Job %s takes --ready-tier %q, want %q", j.Role, j.Name, argAfter(j.Args, "--ready-tier"), want)
		}
	}
	var estimate struct {
		Copies []struct {
			Copy       string  `json:"copy"`
			Hours      float64 `json:"hours"`
			ReadyHours float64 `json:"ready_hours"`
			USD        float64 `json:"usd"`
		} `json:"copies"`
	}
	b, err = os.ReadFile(filepath.Join(tc.state, campaignEstimateFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &estimate); err != nil {
		t.Fatal(err)
	}
	for _, cp := range estimate.Copies {
		if cp.Copy == tableCopyPrepared && cp.Hours != 7 {
			t.Errorf("the prepared copy costs %g instance-hours, want 6h plus its clone's 1h", cp.Hours)
		}
		if want := (3*6000 + 4*1000.0) / campaignMonthHours; cp.Copy == tableCopyPrepared && (cp.ReadyHours != 4 || math.Abs(cp.USD-want) > 0.01) {
			t.Errorf("the prepared copy waits %g h for its clones and costs $%.2f, want 4 h after the 2 h of its build, at the small machine's price, and $%.2f", cp.ReadyHours, cp.USD, want)
		}
		if want := map[string]float64{tableCopyPrepared: 4, tableCopyAPrime: 4}[cp.Copy]; cp.ReadyHours != want {
			t.Errorf("the copy %s is priced for %g h on the small machine, want %g: only prepare brings its copy there", cp.Copy, cp.ReadyHours, want)
		}
	}
	for _, life := range []string{"29m", "30m1s", "0h"} {
		bad := newTestCampaign(t, nil)
		if err := bad.run(append(bad.start, "-m1-life", life)...); err == nil || !strings.Contains(err.Error(), "-m1-life") || len(bad.cluster.creates) != 0 {
			t.Errorf("-m1-life %s ended with %v and creates %v, want refusal before create", life, err, bad.cluster.creates)
		}
	}
}

// One dry run holds Dispatch alone at one rate beside the shared instance at another.
func TestADryRunsShapeTakesItsOwnRateAndLifeFromTheTable(t *testing.T) {
	t.Parallel()
	table := func(tc *testCampaign) map[string]any {
		b, err := os.ReadFile(tc.start[slices.Index(tc.start, "-table")+1])
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		testTableShapeAt(m, 0)["rate_multiple"], testTableShapeAt(m, 0)["run_life"] = 11.7, "20h"
		return m
	}
	tc := newTestCampaign(t, nil)
	tc.start = testDryRunStart(tc.start)
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table(tc))
	if err := tc.run(tc.start...); err != nil && len(tc.cluster.jobs) == 0 {
		t.Fatalf("the dry run made nothing: %v; it printed:\n%s", err, &tc.out)
	}
	own, _ := testTableShapeAt(table(tc), 0)["name"].(string)
	seen := map[bool]bool{}
	for _, j := range tc.stateNow().Jobs {
		made, ok := tc.cluster.jobs[j.Name]
		if !ok || j.Role != campaignRoleShape {
			continue
		}
		after, err := time.Parse(time.RFC3339, argAfter(made.args, "--delete-after"))
		if err != nil {
			t.Fatal(err)
		}
		rate, life := argAfter(made.args, "--rate-multiple"), after.Sub(made.createdAt).Round(time.Minute)
		if mine := j.Shape == own; mine != (rate == "11.7") || mine != (life == 20*time.Hour) {
			t.Errorf("%s's run took the rate %s and the life %s; %s alone has 11.7 and 20h", j.Shape, rate, life, own)
		} else {
			seen[mine] = true
		}
	}
	if !seen[true] || !seen[false] {
		t.Errorf("the dry run made runs of %s %t and of other shapes %t, want both", own, seen[true], seen[false])
	}
	counted := newTestCampaign(t, nil)
	counted.start[slices.Index(counted.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table(counted))
	if err := counted.run(counted.start...); err == nil || !strings.Contains(err.Error(), "rate_multiple of its own") || len(counted.cluster.creates) != 0 {
		t.Errorf("a counted campaign with a shape at a rate of its own ended with %v and made %v, want it refused before any create", err, counted.cluster.creates)
	}
}

func TestCampaignDryRunPostsEachStepOfTheMoveAndOfEachCloneWithItsStartAndEnd(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.start = testDryRunStart(tc.start)
	steps := map[string][]campaignStep{}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
		j := tc.cluster.jobs[name]
		file, names := map[string]string{campaignRoleDerive: "derive.json", campaignRoleShape: shapeRecordFile}[j.role],
			map[string][]string{campaignRoleDerive: {"clone", "set", "checkpoint"}, campaignRoleShape: {"clone", "set"}}[j.role]
		if file == "" {
			return
		}
		path := filepath.Join(dir, file)
		rec := map[string]any{}
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		var s []campaignStep
		for k, n := range names {
			at := func(m int) string { return j.createdAt.Add(time.Duration(m) * time.Minute).UTC().Format(time.RFC3339) }
			s = append(s, campaignStep{Step: n, StartedAt: at(3*k + 1), EndedAt: at(3*k + 2)})
		}
		rec["steps"], steps[name] = s, s
		if err == nil {
			b, err = json.Marshal(rec)
		}
		if err == nil {
			err = os.WriteFile(path, b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]bool{}
	for name, s := range steps {
		roles[tc.cluster.jobs[name].role] = true
		if !slices.ContainsFunc(strings.Split(string(b), "\n"), func(line string) bool {
			return strings.Contains(line, name) && !slices.ContainsFunc(s, func(s campaignStep) bool {
				return !strings.Contains(line, s.Step) || !strings.Contains(line, s.StartedAt) || !strings.Contains(line, s.EndedAt)
			})
		}) {
			t.Errorf("the dry run's %s posts no line of the Job %s with each of its steps %+v by name, start and end:\n%s", campaignResultFile, name, s, b)
		}
	}
	if !roles[campaignRoleDerive] || !roles[campaignRoleShape] {
		t.Errorf("the dry run timed the steps of Jobs of the roles %v, want the move's and the runs'", roles)
	}
}

func TestCampaignPostsEachSharedRunsNeighbourComparison(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.runOn(tc.cluster, neighbourPostTools{tc.tools}, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	result, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		t.Fatal(err)
	}
	shared := 0
	for _, j := range tc.stateNow().Jobs {
		if j.Role != campaignRoleShape || !slices.Contains(tc.cluster.jobs[j.Name].args, "--neighbour-profile") {
			continue
		}
		shared++
		if md, err := os.ReadFile(filepath.Join(j.Dir, strings.TrimSuffix(neighbourCPUFileName, ".json")+".md")); err != nil || !strings.Contains(string(result), string(md)) {
			t.Errorf("the shared run %s's comparison %q (%v) is not in the campaign's %s:\n%s", j.Name, md, err, campaignResultFile, result)
		}
	}
	if shared == 0 {
		t.Errorf("the campaign ran no shared run")
	}
}

func TestCampaignRefusesATenTimesRecordThatTimesNoStepNamingTheFormItNeeds(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "copy.json")
	b, err := json.Marshal(copyRecord{Schema: 1, CopyID: "example-copy", StartedAt: testCampaignSnapshot.Add(2 * time.Hour),
		FinishedAt: testCampaignSnapshot.Add(14 * time.Hour), Multiple: 10})
	if err == nil {
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	tc := newTestCampaign(t, nil)
	tc.start = append(tc.start, "-ten-times-steps", path)
	err = tc.run(tc.start...)
	if err == nil || !strings.Contains(err.Error(), "-ten-times-steps") || !strings.Contains(err.Error(), "started_at") || !strings.Contains(err.Error(), "ended_at") || len(tc.cluster.creates) != 0 {
		t.Errorf("a campaign given the copy's copy.json as -ten-times-steps ended with %v and made %v, want it refused before any create, naming each step's started_at and ended_at it needs",
			err, tc.cluster.creates)
	}
}
