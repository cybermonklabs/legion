package main

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignMatchesAWavesRunsToCampaignPlansByShapeAndKind(t *testing.T) {
	t.Parallel()
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	planned := []campaignPlanReadRun{{Name: "alone-32", Kind: shapeKindControlDelay}, {Name: "alone-32", Kind: shapeKindSecond},
		{Name: "alone-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindControl}, {Name: "prod-32", Kind: shapeKindSecond},
		{Name: "prod-32", Kind: shapeKindControlDelay}}
	at, err := planIndex(runs, planned)
	if want := []int{4, 3, 5, 1, 2, 0}; err != nil || !slices.Equal(at, want) {
		t.Errorf("the runs match campaign-plan's %v (%v), want %v", at, err, want)
	}
	if _, err := planIndex(append(slices.Clone(runs), campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst}), planned); err == nil {
		t.Error("a wave with a run campaign-plan did not plan was matched")
	}
}

func TestCampaignWaitsForTheArchitectOnABlockedCaseAndRunsNoHeldShape(t *testing.T) {
	t.Parallel()
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{Jobs: []*campaignJob{
		{Name: "r1", Role: campaignRoleShape, Shape: "prod-32", Kind: shapeKindControl, State: jobFailed, Failure: "BackoffLimitExceeded"}}}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shape := map[string]any{"name": s.Name}
		if s.Name == "prod-32" {
			shape["stopped"], shape["held"] = "held: late on two dumps in a row", true
		}
		shapes = append(shapes, shape)
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "cases": []any{
		map[string]any{"case": shapeShared, "blocked": "prod-32 is held, and no other shared shape can be named"},
		map[string]any{"case": shapeAlone, "named": "alone-32"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, done := c.decide(&rep, &campaignDump{Index: 1}, false)
	if len(runs) != 0 || done != "" || outcome == nil || !strings.Contains(outcome.Stopped, "the shared case is blocked: prod-32 is held") ||
		!strings.Contains(outcome.Stopped, "the alone case names alone-32") || !strings.Contains(outcome.Stopped, "waits for the architect") {
		t.Fatalf("the decision is runs %v, done %q, outcome %+v, want a wait for the architect naming the blocked case and the decided one", runs, done, outcome)
	}
}

func TestCampaignPutsAHeldShapeRuledFirstAheadOfTheOwedRuns(t *testing.T) {
	t.Parallel()
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	c := &campaign{table: table, st: &campaignState{}}
	var shapes []map[string]any
	for _, s := range table.Shapes {
		shapes = append(shapes, map[string]any{"name": s.Name})
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "rerun": []string{"alone-32"}, "next_dump": []any{
		map[string]any{"shape": "large-48", "kind": "first", "waiting_since": "2026-12-19T06:00:00Z"},
		map[string]any{"shape": "prod-32", "kind": "rerun", "waiting_since": "2026-12-20T06:00:00Z", "held_ruling": "first"},
		map[string]any{"shape": "shared-64", "kind": "rerun", "waiting_since": "2026-12-21T06:00:00Z", "held_ruling": "first"}}})
	var rep campaignReport
	if err == nil {
		err = json.Unmarshal(b, &rep)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, outcome, _ := c.decide(&rep, &campaignDump{Index: 1}, true)
	if outcome != nil || len(runs) != 4 || runs[0].Shape != "prod-32" || runs[1].Shape != "shared-64" || runs[2].Shape != "large-48" ||
		!runs[0].Owed || !runs[1].Owed || !runs[2].Owed || runs[3].Owed {
		t.Errorf("the next dump's runs are %+v (outcome %+v), want prod-32's and shared-64's ruled first ahead, then large-48's, all owed, then alone-32's rerun", runs, outcome)
	}
	for _, refused := range []string{"prod-32=first", "prod-32=later:dispatch://example/1", "db-huge-1=stop:dispatch://example/1", "prod-32",
		"prod-32=person:dispatch://example/1"} {
		if _, err := campaignHeldRuling(table, refused); err == nil {
			t.Errorf("-held-ruling %q was taken", refused)
		}
	}
	for _, taken := range []string{"prod-32=first:dispatch://example/comment/1", "prod-32=window:dispatch://example/comment/1"} {
		if shape, err := campaignHeldRuling(table, taken); err != nil || shape != "prod-32" {
			t.Errorf("-held-ruling %s gave %q, %v", taken, shape, err)
		}
	}
	for _, refused := range []string{"prod-32=first", "prod-32=window:dispatch://example/1", "prod-32=person:dispatch://example/1",
		"db-huge-1=stop:dispatch://example/1", "prod-32=stop:"} {
		if _, err := campaignWindowRuling(table, refused); err == nil {
			t.Errorf("-window-ruling %q was taken", refused)
		}
	}
	for _, taken := range []string{"prod-32=first:dispatch://example/comment/2", "prod-32=stop:dispatch://example/comment/2"} {
		if shape, err := campaignWindowRuling(table, taken); err != nil || shape != "prod-32" {
			t.Errorf("-window-ruling %s gave %q, %v", taken, shape, err)
		}
	}
}

func TestCampaignEndsAnUnjudgedStepForARunWaitingForAPlace(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	table := testShapeTable()
	table["shapes"] = slices.Delete(table["shapes"].([]any), 3, 4)
	table["fleet"].(map[string]any)["places"] = 4
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.cluster.steps = map[string]string{"prod-32": "", "large-48": "", "alone-32": "", "n4-48-inrow": "", "shared-64": "", "ep-32-cache": "prewarm-restart-2"}
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if j := jobOfState(tc.stateNow(), "ep-32-cache", shapeKindFirst); j == nil || j.Yielded != "prewarm-restart-2" {
		t.Errorf("ep-32-cache's first run, its runner in its unjudged default-scope restart, was told to end %q, want prewarm-restart-2 (yields %v)", j.Yielded, tc.cluster.yields)
	}
}

func TestCampaignClassesALateRunByItsPlaceOrItsOwnStart(t *testing.T) {
	t.Parallel()
	ready := testCampaignSnapshot.Add(3 * time.Hour)
	after := func(d time.Duration) *time.Duration { return &d }
	for _, tc := range []struct {
		name                 string
		shape                string
		kind                 shapeRunKind
		now, life, moveLife  time.Duration
		move, place, queued  *time.Duration
		held                 bool
		read                 time.Duration
		unread               bool
		ruled                *time.Duration
		indexHeld, depthHeld bool
		fixed                *time.Duration
		noHoldWait           bool
		late                 bool
		copyFits, cloneFits  bool
		dead, recallWait     bool
		lateCause            string
	}{
		{name: "no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, late: true, copyFits: true},
		{name: "its move still under way in time", shape: "n4-48", now: 23*time.Hour + 40*time.Minute, copyFits: true, cloneFits: true},
		{name: "its move ready too late, a place free since", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, move: after(23*time.Hour + 55*time.Minute), place: after(time.Hour), late: true},
		{name: "its move not ready in time, a place free since", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, place: after(time.Hour), late: true},
		{name: "its copy's life ending before its clone", shape: "prod-32", now: 2 * time.Hour, life: 2*time.Hour + 5*time.Minute, late: true, copyFits: true, cloneFits: true, dead: true},
		{name: "its move's life ending before its clone", shape: "n4-48", now: 2 * time.Hour, move: after(time.Hour), moveLife: 2*time.Hour + 5*time.Minute, late: true, dead: true},
		{name: "a second run queued too late by its verdicts' wait", shape: "prod-32", kind: shapeKindSecond, now: 23*time.Hour + 55*time.Minute, queued: after(23*time.Hour + 55*time.Minute), late: true},
		{name: "a second run queued too late by a recall check that counts toward no hold", shape: "prod-32", kind: shapeKindSecond, now: 23*time.Hour + 55*time.Minute,
			queued: after(23*time.Hour + 55*time.Minute), noHoldWait: true, late: true, recallWait: true},
		{name: "held in its window for the ruling on a database's load", shape: "prod-32", now: 2 * time.Hour, held: true, copyFits: true, cloneFits: true},
		{name: "held past its window for the ruling on a database's load", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, held: true, late: true, copyFits: true,
			lateCause: "for_load_ruling"},
		{name: "ruled on a database's load too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, held: true, ruled: after(23*time.Hour + 52*time.Minute),
			late: true, copyFits: true, lateCause: "for_load_ruling"},
		{name: "ruled on a database's load in time, then no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, held: true, ruled: after(time.Hour),
			late: true, copyFits: true},
		{name: "held for the ruling on a database's load, its move not ready in time", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, held: true, late: true},
		{name: "held in its window with the load not read yet", shape: "prod-32", now: 2 * time.Hour, unread: true, copyFits: true, cloneFits: true},
		{name: "the load never read past its window", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, unread: true, late: true},
		{name: "a load holding nothing read too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, read: 23*time.Hour + 52*time.Minute, late: true},
		{name: "a load read too late for its clone, then ruled", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, held: true,
			read: 23*time.Hour + 52*time.Minute, ruled: after(23*time.Hour + 53*time.Minute), late: true},
		{name: "held in its window for INFRA-7302's fix of its copy's search index build", shape: "prod-32", now: 2 * time.Hour, indexHeld: true, copyFits: true, cloneFits: true},
		{name: "held past its window for INFRA-7302's fix of its copy's search index build", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, late: true,
			copyFits: true, lateCause: "for_search_index_fix"},
		{name: "INFRA-7302's fix come too late for its clone", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, fixed: after(23*time.Hour + 52*time.Minute),
			late: true, copyFits: true, lateCause: "for_search_index_fix"},
		{name: "INFRA-7302's fix come in time, then no place freed in time", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, indexHeld: true, fixed: after(time.Hour),
			late: true, copyFits: true},
		{name: "its move held past its window with its prepared copy for INFRA-7302's fix", shape: "n4-48", now: 23*time.Hour + 55*time.Minute, place: after(time.Hour),
			indexHeld: true, late: true, copyFits: true, lateCause: "for_search_index_fix"},
		{name: "held past its window for the word on the depth of its copy's graph walk", shape: "prod-32", now: 23*time.Hour + 55*time.Minute, depthHeld: true, late: true,
			copyFits: true, lateCause: "for_walk_depth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testStoreCampaign(t, testShapeTable())
			clock := &fakeCampaignClock{at: ready.Add(tc.now)}
			c.dir, c.now, c.out = t.TempDir(), clock.now, io.Discard
			c.records = testRecordsOf(t, c.dir, "c1a2c")
			c.kube = &fakeCampaignCluster{t: t, jobs: map[string]*fakeCampaignJob{}}
			c.st.Config.Clone = campaignDuration(10 * time.Minute)
			prepared := &campaignCopy{Key: tableCopyPrepared, Role: campaignRolePrepare, Shapes: []string{"prod-32"}, Job: "c1a2c-d1-c1", Instance: "example-scratch-p",
				Ready: &ready}
			move := &campaignCopy{Key: "derive-1", Role: campaignRoleDerive, Shapes: []string{"n4-48"}, Job: "c1a2c-d1-c2"}
			if tc.move != nil {
				at := ready.Add(*tc.move)
				move.Ready, move.Instance = &at, "example-scratch-m"
			}
			prepared.Recall = &campaignCopyRecall{WaitedNoHold: tc.noHoldWait}
			if tc.depthHeld {
				prepared.WalkDepth = &campaignWalkDepth{Result: "missed", Breaks: "no depth finds enough"}
			}
			if tc.indexHeld {
				prepared.SearchIndex = &campaignSearchIndexHold{Read: "search_items_search " + testMainSearchIndex, Breaks: "search_items_search is not the head's definition"}
				if tc.fixed != nil {
					at := ready.Add(*tc.fixed)
					prepared.SearchIndex.Fix, prepared.SearchIndex.FixedAt = "dispatch://example/comment/search-index-fix", &at
				}
			}
			c.st.Dumps = []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{prepared, move}}}
			load := &campaignInstanceLoad{Databases: []campaignDatabaseLoad{{Name: "legion_sandbox", Load: "idle", Neighbour: true}}}
			if tc.held {
				load.Databases[0].Load, load.Databases[0].Holds = "load", true
			}
			if !tc.unread {
				at := ready.Add(cmp.Or(tc.read, -time.Hour))
				load.ReadAt = &at
			}
			if tc.ruled != nil {
				at := ready.Add(*tc.ruled)
				load.Ruling, load.RuledAt, load.Ruled = "dispatch://example/comment/load", &at, []string{"legion_sandbox"}
			}
			c.st.InstanceLoad = load
			kind := cmp.Or(tc.kind, shapeKindFirst)
			run := &campaignJob{Name: "c1a2c-d1-w1-r1", Role: campaignRoleShape, Dump: 1, Wave: 1, Shape: tc.shape, Kind: kind, State: jobQueued, CreatedAt: ready,
				Planned: &campaignPlannedRun{Shape: tc.shape, Kind: kind, Job: "c1a2c-d1-w1-r1", Fits: true}}
			if tc.queued != nil {
				run.CreatedAt = ready.Add(*tc.queued)
			}
			if tc.place != nil {
				at := ready.Add(*tc.place)
				run.PlaceAt = &at
			}
			c.st.Jobs = []*campaignJob{
				{Name: prepared.Job, Role: campaignRolePrepare, Dump: 1, Copy: prepared.Key, State: jobSucceeded, Fetched: true, Args: []string{"--delete-after", stampUTC(ready.Add(cmp.Or(tc.life, 30*time.Hour)))}},
				{Name: move.Job, Role: campaignRoleDerive, Dump: 1, Copy: move.Key, State: jobRunning, Args: []string{"--delete-after", stampUTC(ready.Add(cmp.Or(tc.moveLife, 30*time.Hour)))}},
				run}
			plan := filepath.Join(c.dir, "plan-wave-1.json")
			if err := os.WriteFile(plan, []byte(`{"waves": [{"runs": [{"name": "`+tc.shape+`", "copy_fits": true, "clone_fits": true}]}]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			c.st.Waves = []*campaignWaveState{{Dump: 1, Wave: 1, Runs: []campaignPlannedRun{*run.Planned}, Plan: plan}}
			free := float64(1 << 40)
			made, err := c.makeRun(context.Background(), run, campaignRoom{Storage: &free})
			if err != nil || made {
				t.Fatalf("makeRun made %t with %v, want the run not made", made, err)
			}
			var fits struct {
				Waves []struct {
					Runs []struct {
						CopyFits   bool   `json:"copy_fits"`
						CloneFits  bool   `json:"clone_fits"`
						RecallWait bool   `json:"recall_wait"`
						LateCause  string `json:"late_cause"`
					} `json:"runs"`
				} `json:"waves"`
			}
			b, err := os.ReadFile(plan)
			if err == nil {
				err = json.Unmarshal(b, &fits)
			}
			if err != nil {
				t.Fatal(err)
			}
			r := fits.Waves[0].Runs[0]
			serving, _ := c.copyOf(c.st.Dumps[0], tc.shape)
			if (run.State == jobLate) != tc.late || r.CopyFits != tc.copyFits || r.CloneFits != tc.cloneFits || (serving.Dead != "") != tc.dead || r.RecallWait != tc.recallWait ||
				r.LateCause != tc.lateCause {
				t.Errorf("the run is %s (%s), copy_fits %t, clone_fits %t, recall_wait %t and late_cause %q, its copy gone %q; want late %t, copy_fits %t, clone_fits %t, recall_wait %t, late_cause %q, gone %t",
					run.State, run.Late, r.CopyFits, r.CloneFits, r.RecallWait, r.LateCause, serving.Dead, tc.late, tc.copyFits, tc.cloneFits, tc.recallWait, tc.lateCause, tc.dead)
			}
		})
	}
}

func TestCampaignGivesShapesReportTheCasesTheOwnersSpecNamesNone(t *testing.T) {
	t.Parallel()
	for _, refused := range []string{"alone", "alone=", "both=dispatch://example/1"} {
		if _, err := campaignCaseNone(refused); err == nil {
			t.Errorf("-case-none %q was taken", refused)
		}
	}
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	if err := tc.run(append(slices.Clone(tc.start), "-case-none", "alone=dispatch://example/1")...); err == nil || !strings.Contains(err.Error(), "-case-none comes with -resume") {
		t.Errorf("-case-none on a new campaign's start ended with %v, want its refusal", err)
	}
	if err := tc.run(tc.start...); !testStoppedOnAMiss(err, tc.stateNow()) {
		t.Fatalf("the campaign ended with %v, want it stopped on dump 1's miss; it printed:\n%s", err, &tc.out)
	}
	snapshot := tc.clock.now().Truncate(time.Second)
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	before := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-case-none", "alone=dispatch://example/1", "-case-none", "alone=dispatch://example/2")
	if st := tc.stateNow(); err != nil || !slices.Equal(st.CaseNone, []string{"alone=dispatch://example/2"}) || len(tc.tools.reports) == before {
		t.Fatalf("-resume -case-none ended with %v, the state keeping %v after %d reports, want alone's last and a report; it printed:\n%s", err, st.CaseNone, len(tc.tools.reports)-before, &tc.out)
	}
	for _, args := range tc.tools.reports[before:] {
		if argAfter(args, "-case-none") != "alone=dispatch://example/2" {
			t.Errorf("shapes-report ran with %v, want -case-none alone=dispatch://example/2", args)
		}
	}
}

func TestCampaignMovesASecondRunAndItsControlsTogether(t *testing.T) {
	t.Parallel()
	var runs []campaignPlannedRun
	for _, shape := range []string{"prod-32", "alone-32", "shared-64"} {
		for _, kind := range []shapeRunKind{shapeKindSecond, shapeKindControl, shapeKindControlDelay} {
			runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind})
		}
	}
	runs = append(runs, campaignPlannedRun{Shape: "large-48", Kind: shapeKindRerun}, campaignPlannedRun{Shape: "n4-48", Kind: shapeKindFirst})
	fits := []bool{true, true, false, false, true, true, true, true, true, false, true}
	if got, want := trioFits(runs, fits), []bool{false, false, false, false, false, false, true, true, true, false, true}; !slices.Equal(got, want) {
		t.Errorf("the runs fit %v, want %v: each late run's second run and controls moved with it, the rest as planned", got, want)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := writeIndentedJSON(path, map[string]any{"headroom": true, "waves": []any{map[string]any{"runs": []any{
		map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}, map[string]any{"name": "prod-32", "clone_fits": true, "replay_fits": true}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := markPlanUnfit(path, []int{1}, runLateOwnSteps, true); err != nil {
		t.Fatal(err)
	}
	plan, _, err := readStepFile[campaignPlanRead](path, "plan", "a campaign-plan output", false)
	if err != nil || !plan.Headroom || len(plan.Waves) != 1 || !plan.Waves[0].Runs[0].CloneFits || plan.Waves[0].Runs[1].CloneFits || !plan.Waves[0].Runs[1].ReplayFits {
		t.Errorf("the plan reads %+v (%v), want its second run marked as not fitting and the rest kept", plan, err)
	}
	raw, _, _ := readStepFile[struct {
		Waves []struct {
			Runs []map[string]any `json:"runs"`
		} `json:"waves"`
	}](path, "plan", "a campaign-plan output", false)
	if r := raw.Waves[0].Runs; r[1]["copy_fits"] != false || r[1]["recall_wait"] != true || r[0]["recall_wait"] != nil {
		t.Errorf("the plan's runs read %v, want the second late from its own steps with recall_wait, the first unmarked", r)
	}
}
