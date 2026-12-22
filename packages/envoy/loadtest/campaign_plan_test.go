package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// testPlanSteps are the step times every campaign-plan test gives: each run's clone, warm-up,
// window, headroom steps and restart steps, on a dump snapshotted at midnight on 1 December.
var testPlanSteps = []string{"-dump-snapshot", "2026-12-01T00:00:00Z", "-clone", "30m", "-warmup", "10m",
	"-window", "1h", "-headroom", "1h", "-restarts", "20m"}

func runCampaignPlanOn(t *testing.T, args ...string) campaignPlan {
	t.Helper()
	out := filepath.Join(t.TempDir(), "plan.json")
	if err := runCampaignPlan(append(append([]string{"-out", out}, testPlanSteps...), args...)); err != nil {
		t.Fatalf("campaign-plan: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var plan campaignPlan
	if err := json.Unmarshal(b, &plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(out), "plan.md")); err != nil {
		t.Fatalf("no Markdown beside the plan: %v", err)
	}
	return plan
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// planRun is the run named name in wave (1 for the first) of plan.
func planRun(t *testing.T, plan campaignPlan, wave int, name string) campaignRun {
	t.Helper()
	if wave > len(plan.Waves) {
		t.Fatalf("the plan holds %d waves, not %d", len(plan.Waves), wave)
	}
	for _, r := range plan.Waves[wave-1].Runs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("wave %d holds no run %s", wave, name)
	return campaignRun{}
}

func TestCampaignPlanStartsEachWaveWhenTheLongestRunBeforeItEnds(t *testing.T) {
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,b=2h", "-wave", "c=30m")
	if !plan.Headroom || len(plan.HeadroomMissed) != 0 {
		t.Fatalf("headroom=%v missed=%+v, want it kept: every replay starts by midnight on 2 December", plan.Headroom, plan.HeadroomMissed)
	}
	// a: clone 06:00, replay 07:30, headroom 08:40, end 10:00; b: replay 08:30, headroom 09:40, end
	// 11:00; c: clone 11:00, replay 12:00, no headroom, end 13:30.
	for _, c := range []struct {
		wave           int
		name           string
		clone, replay  string
		headroom, ends string
	}{
		{1, "a", "2026-12-01T06:00:00Z", "2026-12-01T07:30:00Z", "2026-12-01T08:40:00Z", "2026-12-01T10:00:00Z"},
		{1, "b", "2026-12-01T06:00:00Z", "2026-12-01T08:30:00Z", "2026-12-01T09:40:00Z", "2026-12-01T11:00:00Z"},
		{2, "c", "2026-12-01T11:00:00Z", "2026-12-01T12:00:00Z", "", "2026-12-01T13:30:00Z"},
	} {
		r := planRun(t, plan, c.wave, c.name)
		if !r.CloneStart.Equal(at(t, c.clone)) || !r.ReplayStart.Equal(at(t, c.replay)) || !r.End.Equal(at(t, c.ends)) || !r.ReplayFits {
			t.Fatalf("%s: clone %s replay %s end %s fits %v, want clone %s replay %s end %s, fitting", c.name, r.CloneStart, r.ReplayStart, r.End, r.ReplayFits, c.clone, c.replay, c.ends)
		}
		if (c.headroom == "") != (r.HeadroomStart == nil) || (r.HeadroomStart != nil && !r.HeadroomStart.Equal(at(t, c.headroom))) {
			t.Fatalf("%s: headroom start %v, want %q (none where empty): only wave 1's runs take the headroom steps", c.name, r.HeadroomStart, c.headroom)
		}
	}
	if w := plan.Waves[1]; !w.Start.Equal(at(t, "2026-12-01T11:00:00Z")) || !w.End.Equal(at(t, "2026-12-01T13:30:00Z")) {
		t.Fatalf("wave 2: %s to %s, want 11:00, when b, wave 1's longest run, ends, to 13:30", w.Start, w.End)
	}
}

func TestCampaignPlanDropsTheHeadroomWhenItPushesALaterWavesReplayPastTheDump(t *testing.T) {
	// With the headroom wave 1 ends at 23:30 and c's replay starts at 00:30, past midnight; without
	// it wave 1 ends at 22:30 and c's replay starts at 23:30.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T18:30:00Z", "-wave", "a=1h,b=2h", "-wave", "c=30m")
	if plan.Headroom {
		t.Fatal("headroom kept, though in wave 1's runs it starts c's replay in wave 2 past 24 h of the snapshot")
	}
	if len(plan.HeadroomMissed) != 1 || plan.HeadroomMissed[0].Name != "c" || plan.HeadroomMissed[0].Wave != 2 ||
		!plan.HeadroomMissed[0].ReplayStart.Equal(at(t, "2026-12-02T00:30:00Z")) {
		t.Fatalf("headroom_missed = %+v, want wave 2's c, whose replay the headroom put at 00:30", plan.HeadroomMissed)
	}
	if c := planRun(t, plan, 2, "c"); !c.ReplayFits || !c.ReplayStart.Equal(at(t, "2026-12-01T23:30:00Z")) {
		t.Fatalf("c: replay %s fits %v, want 23:30, fitting, in the plan without the headroom", c.ReplayStart, c.ReplayFits)
	}
	if a := planRun(t, plan, 1, "a"); a.HeadroomStart != nil {
		t.Fatalf("a: headroom start %s, want none in the plan without the headroom", a.HeadroomStart)
	}
}

func TestCampaignPlanPlansAReplayPastTheDump(t *testing.T) {
	// slow's replay starts at 00:30 on 2 December, and wave 2 waits for it to end at 02:00.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,slow=18h", "-wave", "c=30m")
	for _, c := range []struct {
		wave int
		name string
		fits bool
	}{{1, "a", true}, {1, "slow", false}, {2, "c", false}} {
		if r := planRun(t, plan, c.wave, c.name); r.ReplayFits != c.fits {
			t.Fatalf("%s: replay %s fits %v, want %v", c.name, r.ReplayStart, r.ReplayFits, c.fits)
		}
	}
	if plan.Headroom {
		t.Fatal("headroom kept, though a planned replay starts past 24 h of the snapshot with it")
	}
}

func TestCampaignPlanAddsARestoreForEachRouteOfThePreviousReport(t *testing.T) {
	root := t.TempDir()
	runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 25*time.Hour, "HYPERDISK_BALANCED", "n4-48")},
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("n4-48", 3000, nil), testDump1, "copy-hd", "first", 1)),
	)
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "prod-32=1h,n4-48=1h",
		"-previous", filepath.Join(root, "out", shapesReportFile))
	if len(plan.Restores) != 2 || plan.Restores[0].Kind != campaignRestoreFirst || plan.Restores[1].Kind != campaignRestoreRoute ||
		plan.Restores[1].DiskType != "HYPERDISK_BALANCED" || !slices.Equal(plan.Restores[1].Shapes, []string{"n4-48"}) {
		t.Fatalf("restores = %+v, want the first restore and one onto HYPERDISK_BALANCED for n4-48, whose move was late", plan.Restores)
	}
	inTime := t.TempDir()
	runShapesReportIn(t, inTime, nil, on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1))
	if plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h",
		"-previous", filepath.Join(inTime, "out", shapesReportFile)); len(plan.Restores) != 1 || plan.Restores[0].Kind != campaignRestoreFirst {
		t.Fatalf("restores = %+v from a previous report with no route, want the first restore alone", plan.Restores)
	}
}

func TestCampaignPlanPlacesTheLongestWaitingRunsFirst(t *testing.T) {
	previous := filepath.Join(t.TempDir(), "shapes.json")
	if err := os.WriteFile(previous, []byte(`{"next_dump_routes": [], "next_dump": [
		{"shape": "ep-32", "kind": "second", "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-24T00:00:00Z"},
		{"shape": "n4-48", "kind": "first", "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-17T00:00:00Z"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "b=1h,ep-32=2h", "-wave", "n4-48=30m,d=1h", "-previous", previous)
	if len(plan.Owed) != 2 || plan.Owed[0].Shape != "n4-48" || plan.Owed[1].Shape != "ep-32" {
		t.Fatalf("owed = %+v, want n4-48, waiting since 17 November, before ep-32", plan.Owed)
	}
	var waves [][]string
	for _, w := range plan.Waves {
		var names []string
		for _, r := range w.Runs {
			names = append(names, r.Name+":"+string(r.Kind))
		}
		waves = append(waves, names)
	}
	if len(waves) != 2 || !slices.Equal(waves[0], []string{"n4-48:first", "ep-32:second"}) || !slices.Equal(waves[1], []string{"b:", "d:"}) {
		t.Fatalf("waves = %v, want the owed runs n4-48 and ep-32 in wave 1's places, then b and d, each wave of two", waves)
	}
	if r := planRun(t, plan, 1, "n4-48"); r.GraphWaitS != 1800 {
		t.Fatalf("n4-48: graph wait %gs, want the 30m its -wave gives", r.GraphWaitS)
	}
	if err := runCampaignPlan(append(append([]string{"-out", filepath.Join(t.TempDir(), "plan.json")}, testPlanSteps...),
		"-copy-ready", "2026-12-01T06:00:00Z", "-wave", "b=1h", "-previous", previous)); err == nil || !strings.Contains(err.Error(), "n4-48") {
		t.Fatalf("err = %v, want a refusal naming n4-48, an owed run no -wave gives a graph wait", err)
	}
}

func TestCampaignPlanRefusesInputsItCannotPlan(t *testing.T) {
	ready := []string{"-copy-ready", "2026-12-01T06:00:00Z"}
	notReport := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(notReport, []byte(`{"waves": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{ready, "-wave"},
		{append(ready, "-wave", "a"), "-wave"},
		{append(ready, "-wave", "a=-1h"), "-1h"},
		{[]string{"-copy-ready", "2026-11-30T06:00:00Z", "-wave", "a=1h"}, "-copy-ready"},
		{append(ready, "-wave", "a=1h", "-headroom", "-2h"), "-headroom"},
		{append(ready, "-wave", "a=1h", "-out", filepath.Join(t.TempDir(), "plan.txt")), "-out"},
		{append(ready, "-wave", "a=1h", "-previous", notReport), "-previous"},
	} {
		args := append(append([]string{"-out", filepath.Join(t.TempDir(), "plan.json")}, testPlanSteps...), c.args...)
		if err := runCampaignPlan(args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: err = %v, want a refusal naming %s", c.args, err, c.want)
		}
	}
}
