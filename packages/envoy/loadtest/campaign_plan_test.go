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

func TestCampaignPlanDropsTheHeadroomWhenItPushesALaterWavesReplayPastItsStartBy(t *testing.T) {
	// The copy is ready at 18:30, so every run starts by 18:30 on 2 December. With the headroom wave
	// 1 ends at 18:00 and c's replay starts at 19:00; without it wave 1 ends at 17:00 and c's starts
	// at 18:00.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T18:30:00Z", "-wave", "a=1h,b=20h30m", "-wave", "c=30m")
	if plan.Headroom {
		t.Fatal("headroom kept, though in wave 1's runs it starts c's replay in wave 2 past its start_by")
	}
	if len(plan.HeadroomMissed) != 1 || plan.HeadroomMissed[0].Name != "c" || plan.HeadroomMissed[0].Wave != 2 ||
		!plan.HeadroomMissed[0].ReplayStart.Equal(at(t, "2026-12-02T19:00:00Z")) {
		t.Fatalf("headroom_missed = %+v, want wave 2's c, whose replay the headroom put at 19:00", plan.HeadroomMissed)
	}
	if c := planRun(t, plan, 2, "c"); !c.ReplayFits || !c.ReplayStart.Equal(at(t, "2026-12-02T18:00:00Z")) || !c.StartBy.Equal(at(t, "2026-12-02T18:30:00Z")) {
		t.Fatalf("c: replay %s fits %v start_by %s, want 18:00, fitting, by 18:30, in the plan without the headroom", c.ReplayStart, c.ReplayFits, c.StartBy)
	}
	if a := planRun(t, plan, 1, "a"); a.HeadroomStart != nil {
		t.Fatalf("a: headroom start %s, want none in the plan without the headroom", a.HeadroomStart)
	}
}

func TestCampaignPlanPlansAReplayPastItsStartBy(t *testing.T) {
	// slow's replay starts at 06:30 on 2 December, past its start_by of 06:00, and wave 2 waits for it.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,slow=24h", "-wave", "c=30m")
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

func TestCampaignPlanNeverHostsARecallCheckOnTheBasesControl(t *testing.T) {
	previous := filepath.Join(t.TempDir(), "shapes.json")
	if err := os.WriteFile(previous, []byte(`{"next_dump_routes": [], "next_dump": [
		{"shape": "base", "kind": "control", "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-24T00:00:00Z"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// base ends first, but runs main's build, so a, the copy's next run to end, hosts the check.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "base=30m,a=1h", "-previous", previous,
		"-recall-time", "1h", "-recall-copy", "prepared=base,a")
	if len(plan.Recalls) != 1 || plan.Recalls[0].Run != "a" {
		t.Fatalf("recalls = %+v, want the check on a, never on base's control", plan.Recalls)
	}
}

func TestCampaignPlanPlacesAHeldShapesRunRuledPendingAheadOfEveryOwedRun(t *testing.T) {
	for _, ruling := range []string{shapeHeldFirst} {
		previous := filepath.Join(t.TempDir(), "shapes.json")
		if err := os.WriteFile(previous, []byte(`{"next_dump_routes": [], "next_dump": [
		{"shape": "ep-32", "kind": "second", "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-17T00:00:00Z"},
		{"shape": "n4-48", "kind": "second", "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-24T00:00:00Z", "held_ruling": "`+ruling+`"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		// On one place n4-48, pending again on its ruling, takes it before ep-32, which has waited longer.
		plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-places", "1", "-wave", "b=1h,ep-32=2h", "-wave", "n4-48=30m", "-previous", previous)
		if len(plan.Owed) != 2 || plan.Owed[0].Shape != "n4-48" || plan.Owed[0].HeldRuling != ruling {
			t.Fatalf("%s: owed = %+v, want n4-48, ruled %s, ahead of ep-32", ruling, plan.Owed, ruling)
		}
		if n, e := planRun(t, plan, 1, "n4-48"), planRun(t, plan, 1, "ep-32"); !n.CloneStart.Equal(at(t, "2026-12-01T06:00:00Z")) || !e.CloneStart.Equal(n.End) {
			t.Fatalf("%s: n4-48 clones at %s, ep-32 at %s, want n4-48 at 06:00 on the one place and ep-32 when it ends, %s", ruling, n.CloneStart, e.CloneStart, n.End)
		}
	}
}

func TestCampaignPlanTakesAWaitFromTheScopesBytesOverTheRate(t *testing.T) {
	// a's scope holds 7.2 TB, read cold at 2 GB/s: an hour's wait, so its replay starts at 07:30.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a,b=30m", "-scope-bytes", "a=7.2e12", "-rate", "a=2e9")
	a := planRun(t, plan, 1, "a")
	if a.GraphWaitS != 3600 || !a.ReplayStart.Equal(at(t, "2026-12-01T07:30:00Z")) || a.WaitBytes != 7.2e12 || a.WaitRateBytesPerS != 2e9 {
		t.Fatalf("a: wait %gs from %g bytes at %g B/s, replay %s, want 3600s from 7.2e12 at 2e9, replay 07:30", a.GraphWaitS, a.WaitBytes, a.WaitRateBytesPerS, a.ReplayStart)
	}
	if b := planRun(t, plan, 1, "b"); b.GraphWaitS != 1800 || b.WaitBytes != 0 {
		t.Fatalf("b: wait %gs from %g bytes, want its given 30m and no bytes", b.GraphWaitS, b.WaitBytes)
	}
}

func TestCampaignPlanClonesEachRunOnceAPlaceIsFreeAndItsCopyIsReady(t *testing.T) {
	// The A' copy is ready at 09:00, three hours after the prepared copy. On two places b and a, of
	// the prepared copy, clone at 06:00, though x, of the A' copy, waits longest: no place waits on
	// a copy. a ends at 10:00, and x clones on its place.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-places", "2", "-wave", "x=3h,b=2h,a=1h", "-copy", "aprime=x@2026-12-01T09:00:00Z")
	for name, clone := range map[string]string{"a": "2026-12-01T06:00:00Z", "b": "2026-12-01T06:00:00Z", "x": "2026-12-01T10:00:00Z"} {
		if r := planRun(t, plan, 1, name); !r.CloneStart.Equal(at(t, clone)) {
			t.Fatalf("%s clones at %s, want %s", name, r.CloneStart, clone)
		}
	}
	if len(plan.Copies) != 1 || plan.Copies[0].Copy != "aprime" || !plan.Copies[0].Ready.Equal(at(t, "2026-12-01T09:00:00Z")) {
		t.Fatalf("copies = %+v, want the A' copy, ready at 09:00", plan.Copies)
	}
}

func TestCampaignPlanGivesEachFreedPlaceToTheFirstRunWhoseCopyIsReady(t *testing.T) {
	// Two copies and n4-48's move: the prepared copy at 06:00 (prod-32, a, b), the move onto
	// Hyperdisk ending at 09:00 (n) and the A' copy at 12:00 (x). On two places a and b clone at
	// 06:00; b's place frees at 09:30 and goes to n, x's copy not ready; a's at 11:00 to prod-32,
	// last in order but the one ready; n's at 12:45 to x.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-places", "2", "-wave", "prod-32=3h,a=2h,x=1h,b=30m,n=15m",
		"-move", "hd=n@2026-12-01T09:00:00Z", "-copy", "aprime=x@2026-12-01T12:00:00Z")
	for name, clone := range map[string]string{"a": "2026-12-01T06:00:00Z", "b": "2026-12-01T06:00:00Z", "n": "2026-12-01T09:30:00Z",
		"prod-32": "2026-12-01T11:00:00Z", "x": "2026-12-01T12:45:00Z"} {
		if r := planRun(t, plan, 1, name); !r.CloneStart.Equal(at(t, clone)) {
			t.Fatalf("%s clones at %s, want %s", name, r.CloneStart, clone)
		}
	}
}

func TestCampaignPlanGivesAFreePlaceToASecondRunAheadOfAFirstRunWhoseCopyIsNotReady(t *testing.T) {
	// On two places b and a, first runs of the prepared copy, clone at 06:00. a's place frees at
	// 10:00 and goes to c, a first run, ahead of s, a cheaper second run; b's at 11:00 to s, since x's
	// A' copy is ready only at 12:00; c's at 13:30 to x.
	args := []string{"-copy-ready", "2026-12-01T06:00:00Z", "-places", "2", "-wave", "a:first=1h,b:first=2h,x:first=1h,c:first=30m,s:second=30m",
		"-copy", "aprime=x@2026-12-01T12:00:00Z"}
	for _, p := range []string{"a=5000", "b=5000", "x=5000", "c=5000", "s=1000"} {
		args = append(args, "-price", p)
	}
	plan := runCampaignPlanOn(t, args...)
	for name, clone := range map[string]string{"a": "2026-12-01T06:00:00Z", "b": "2026-12-01T06:00:00Z", "c": "2026-12-01T10:00:00Z",
		"s": "2026-12-01T11:00:00Z", "x": "2026-12-01T13:30:00Z"} {
		if r := planRun(t, plan, 1, name); !r.CloneStart.Equal(at(t, clone)) {
			t.Fatalf("%s clones at %s, want %s", name, r.CloneStart, clone)
		}
	}
	if s := planRun(t, plan, 1, "s"); s.Kind != shapeKindSecond {
		t.Fatalf("s's kind is %q, want second, as its -wave gives it", s.Kind)
	}
	if err := runCampaignPlan(append(append([]string{"-out", filepath.Join(t.TempDir(), "plan.json")}, testPlanSteps...),
		"-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a:later=1h")); err == nil || !strings.Contains(err.Error(), "later") {
		t.Fatalf("err = %v, want a refusal naming the kind later", err)
	}
}

func TestCampaignPlanPlansAnOwedRunForLostReadingsOnItsStepsAlone(t *testing.T) {
	previous := filepath.Join(t.TempDir(), "shapes.json")
	if err := os.WriteFile(previous, []byte(`{"next_dump_routes": [], "next_dump": [
		{"shape": "a", "kind": "second", "steps": ["1", "2"], "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-24T00:00:00Z"},
		{"shape": "e", "kind": "first", "steps": ["1", "2", "restart-2"], "dump_snapshot": "2026-11-24T00:00:00Z", "waiting_since": "2026-11-24T00:00:00Z"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Each replays at 07:30 and ends its window at 08:40: a there, e after its restart steps at
	// 09:00, and b, owed nothing, after the headroom and restart steps at 10:00.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,e=1h,b=1h", "-previous", previous)
	for _, c := range []struct {
		name, end string
		headroom  bool
		steps     []string
	}{{"a", "2026-12-01T08:40:00Z", false, []string{"1", "2"}}, {"e", "2026-12-01T09:00:00Z", false, []string{"1", "2", "restart-2"}}, {"b", "2026-12-01T10:00:00Z", true, nil}} {
		if r := planRun(t, plan, 1, c.name); !r.End.Equal(at(t, c.end)) || (r.HeadroomStart != nil) != c.headroom || !slices.Equal(r.Steps, c.steps) {
			t.Fatalf("%s: end %s, headroom %v, steps %v, want %s, %v, %v", c.name, r.End, r.HeadroomStart != nil, r.Steps, c.end, c.headroom, c.steps)
		}
	}
}

func TestCampaignPlanClonesEveryRunAPlaceFreesForInTime(t *testing.T) {
	// On one place a clones at 00:30, starts by 00:30 on 3 December and ends at 02:30. b's clone
	// waits for that place, held by a, ahead of it in the order, past b's start_by: late for want of
	// a place. d is n4-48's run on the prepared copy moved onto Hyperdisk, its move ending at 00:15
	// on 3 December, too late to make and patch its clone by its start_by, the prepared copy's: late
	// from its own steps.
	plan := runCampaignPlanOn(t, "-dump-snapshot", testDump1, "-copy-ready", "2026-12-02T00:30:00Z", "-places", "1", "-wave", "a=23h,b=1h,d=10m",
		"-move", "hd=d@2026-12-03T00:15:00Z")
	for _, c := range []struct {
		name                string
		copyFits, cloneFits bool
	}{{"a", true, true}, {"b", true, false}, {"d", false, false}} {
		if r := planRun(t, plan, 1, c.name); r.CopyFits != c.copyFits || r.CloneFits != c.cloneFits || !r.StartBy.Equal(at(t, "2026-12-03T00:30:00Z")) {
			t.Fatalf("%s: copy fits %v, clone fits %v, start_by %s, want %v, %v, by 00:30 on 3 December", c.name, r.CopyFits, r.CloneFits, r.StartBy, c.copyFits, c.cloneFits)
		}
	}
	root := t.TempDir()
	path := filepath.Join(root, "plan.json")
	if err := writeIndentedJSON(path, plan); err != nil {
		t.Fatal(err)
	}
	sum, _ := runShapesReportIn(t, root, []string{"-plan", path}, on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1))
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"b:", "d:"}) {
		t.Fatalf("next_dump = %v, want the planned runs of b, which had no place, and d, whose move ended late", owed)
	}
}

func TestCampaignPlanMarksAnN448WhoseMoveEndsWithEveryPlaceTakenLateFromItsOwnSteps(t *testing.T) {
	// The prepared copy is ready at 00:30 on 2 December and n4-48's move ends at 01:30. On two places
	// a clones at once, and s, a second run, takes the other place ahead of n4-48 during its move;
	// both end at 01:00 on 3 December, too late for n4-48's clone by its start_by, 00:30 on 3
	// December, 24 hours after the prepared copy was ready. Its steps would have fitted on a place
	// free when its move ended, but s, behind it in the order, held that place: its move made it late.
	plan := runCampaignPlanOn(t, "-dump-snapshot", testDump1, "-copy-ready", "2026-12-02T00:30:00Z", "-places", "2",
		"-wave", "a:first=22h30m,n4-48:first=1h,s:second=22h30m", "-move", "hd=n4-48@2026-12-02T01:30:00Z")
	if s := planRun(t, plan, 1, "s"); !s.CloneStart.Equal(at(t, "2026-12-02T00:30:00Z")) {
		t.Fatalf("s clones at %s, want 00:30, on the place n4-48's move leaves free", s.CloneStart)
	}
	if n := planRun(t, plan, 1, "n4-48"); n.CopyFits || n.CloneFits || !n.CloneStart.Equal(at(t, "2026-12-03T01:00:00Z")) || !n.StartBy.Equal(at(t, "2026-12-03T00:30:00Z")) {
		t.Fatalf("n4-48: clone %s, start_by %s, copy fits %v, clone fits %v, want a clone at 01:00 on 3 December past its start_by of 00:30, late from its own steps (copy_fits and clone_fits false)",
			n.CloneStart, n.StartBy, n.CopyFits, n.CloneFits)
	}
}

func TestCampaignPlanClonesARunAtOnceOnAFreePlaceWhenItsLateCopyComes(t *testing.T) {
	// On two places a clones at 00:30 and the other place stays free; d's copy comes at 05:45 and d
	// clones on the free place then, within 24 hours of its copy's ready time.
	plan := runCampaignPlanOn(t, "-dump-snapshot", testDump1, "-copy-ready", "2026-12-02T00:30:00Z", "-places", "2", "-wave", "a=3h,d=10m",
		"-copy", "late=d@2026-12-02T05:45:00Z")
	if d := planRun(t, plan, 1, "d"); !d.CloneStart.Equal(at(t, "2026-12-02T05:45:00Z")) || !d.CopyFits || !d.CloneFits {
		t.Fatalf("d: clone %s, copy fits %v, clone fits %v, want 05:45, when its copy came, in time", d.CloneStart, d.CopyFits, d.CloneFits)
	}
}

func TestCampaignPlanQueuesAWavesRunsPastItsPlaces(t *testing.T) {
	// On two places a ends at 10:00 and b at 11:00, so c clones on a's place at 10:00, replays at
	// 11:00 and, a wave 1 run, takes the headroom steps: it ends at 13:30, and so does the wave.
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,b=2h,c=30m", "-places", "2")
	if c := planRun(t, plan, 1, "c"); !c.CloneStart.Equal(at(t, "2026-12-01T10:00:00Z")) || !c.ReplayStart.Equal(at(t, "2026-12-01T11:00:00Z")) ||
		!plan.Waves[0].End.Equal(at(t, "2026-12-01T13:30:00Z")) || plan.Places != 2 {
		t.Fatalf("c: clone %s replay %s, wave 1 ends %s, places %d, want 10:00 on the first place to free, 11:00, 13:30 and 2",
			c.CloneStart, c.ReplayStart, plan.Waves[0].End, plan.Places)
	}
}

func TestCampaignPlanQueuesProd32AsWave1sSeventhRunAndFitsItFromItsStart(t *testing.T) {
	// f has the shortest graph wait of the six, yet prod-32 waits for a place. With the headroom steps
	// f ends at 16:30 on 2 December and prod-32 would replay at 19:00, past its start_by of 18:30;
	// with none f ends at 15:30 and prod-32 replays at 18:00.
	waves := []string{"-copy-ready", "2026-12-01T18:30:00Z", "-wave", "prod-32=2h,a=20h,b=20h,c=20h,d=20h,e=20h,f=19h"}
	plan := runCampaignPlanOn(t, waves...)
	if plan.Headroom || len(plan.HeadroomMissed) != 1 || plan.HeadroomMissed[0].Name != "prod-32" || !plan.HeadroomMissed[0].ReplayStart.Equal(at(t, "2026-12-02T19:00:00Z")) {
		t.Fatalf("headroom=%v missed=%+v, want it dropped for prod-32's replay at 19:00 on the first free place", plan.Headroom, plan.HeadroomMissed)
	}
	if p := planRun(t, plan, 1, "prod-32"); !p.CloneStart.Equal(at(t, "2026-12-02T15:30:00Z")) || !p.ReplayStart.Equal(at(t, "2026-12-02T18:00:00Z")) || !p.ReplayFits {
		t.Fatalf("prod-32: clone %s replay %s fits %v, want 15:30 when f's place frees, 18:00, fitting", p.CloneStart, p.ReplayStart, p.ReplayFits)
	}
	if f := planRun(t, plan, 1, "f"); !f.CloneStart.Equal(at(t, "2026-12-01T18:30:00Z")) {
		t.Fatalf("f: clone %s, want 18:30: the seventh is prod-32, not the run with the shortest prewarm", f.CloneStart)
	}
	plan = runCampaignPlanOn(t, append(slices.Clone(waves), "-seventh", "f")...)
	if p, f := planRun(t, plan, 1, "prod-32"), planRun(t, plan, 1, "f"); !p.CloneStart.Equal(at(t, "2026-12-01T18:30:00Z")) || !f.CloneStart.Equal(at(t, "2026-12-01T22:30:00Z")) {
		t.Fatalf("-seventh f: prod-32 clones at %s, f at %s, want 18:30 and 22:30, when prod-32, the one two-hour run, ends", p.CloneStart, f.CloneStart)
	}
}

func TestCampaignPlanPricesTheRunsInstanceHours(t *testing.T) {
	waves := []string{"-copy-ready", "2026-12-01T06:00:00Z", "-wave", "a=1h,large-48=2h", "-wave", "c=30m"}
	// a lives 06:00 to 10:00, large-48 06:00 to 11:00, c 11:00 to 13:30: 11.5 instance-hours. At 730
	// USD a month an hour costs 1 USD: a 4 USD, large-48 10 at twice that, c 25 at ten times.
	plan := runCampaignPlanOn(t, append(slices.Clone(waves), "-price", "a=730", "-price", "large-48=1460", "-price", "c=7300")...)
	if plan.InstanceHours != 11.5 || plan.InstanceUSD == nil || *plan.InstanceUSD != 39 {
		t.Fatalf("instance hours %g at %v USD, want 11.5 at 39", plan.InstanceHours, plan.InstanceUSD)
	}
	if c := planRun(t, plan, 2, "c"); c.InstanceHours != 2.5 || c.InstanceUSD == nil || *c.InstanceUSD != 25 {
		t.Fatalf("c: %g hours at %v USD, want 2.5 at 25", c.InstanceHours, c.InstanceUSD)
	}
	if plan := runCampaignPlanOn(t, waves...); plan.InstanceHours != 11.5 || plan.InstanceUSD != nil {
		t.Fatalf("with no -price: %g hours at %v USD, want 11.5 and no price", plan.InstanceHours, plan.InstanceUSD)
	}
	args := append(append([]string{"-out", filepath.Join(t.TempDir(), "plan.json")}, testPlanSteps...), append(slices.Clone(waves), "-price", "a=730", "-price", "c=7300")...)
	if err := runCampaignPlan(args); err == nil || !strings.Contains(err.Error(), "large-48") {
		t.Fatalf("err = %v, want a refusal naming large-48, a run -price leaves out", err)
	}
}

func TestCampaignPlanHoldsEachCopysRecallCheckAfterItsHostRun(t *testing.T) {
	plan := runCampaignPlanOn(t, "-copy-ready", "2026-12-01T06:00:00Z", "-wave", "b=2h,a=1h,c=30m", "-wave", "d=30m",
		"-recall-time", "2h", "-recall-copy", "prepared=b,a,d", "-recall-copy", "aprime=c")
	// a's restart steps start first of the prepared copy's runs: it ends at 10:00 and b at 11:00, so
	// a hosts that check, 10:00 to 12:00, and wave 2 starts at 12:00. c hosts the A' copy's check,
	// which starts first.
	want := []campaignRecall{
		{Copy: "aprime", Run: "c", Wave: 1, Start: at(t, "2026-12-01T09:30:00Z"), End: at(t, "2026-12-01T11:30:00Z")},
		{Copy: "prepared", Run: "a", Wave: 1, Start: at(t, "2026-12-01T10:00:00Z"), End: at(t, "2026-12-01T12:00:00Z")},
	}
	if len(plan.Recalls) != len(want) {
		t.Fatalf("recalls = %+v, want %+v", plan.Recalls, want)
	}
	for i, rc := range plan.Recalls {
		if rc.Copy != want[i].Copy || rc.Run != want[i].Run || rc.Wave != want[i].Wave || !rc.Start.Equal(want[i].Start) || !rc.End.Equal(want[i].End) {
			t.Fatalf("recalls = %+v, want %+v", plan.Recalls, want)
		}
	}
	if w := plan.Waves[1]; !w.Start.Equal(at(t, "2026-12-01T12:00:00Z")) {
		t.Fatalf("wave 2 starts at %s, want 12:00, when a's recall check ends", w.Start)
	}
	if a := planRun(t, plan, 1, "a"); a.RecallEnd == nil || a.InstanceHours != 6 {
		t.Fatalf("a: recall end %v, %g instance-hours, want 12:00 and 6: its instance lives until its check ends", a.RecallEnd, a.InstanceHours)
	}
	if b := planRun(t, plan, 1, "b"); b.RecallEnd != nil {
		t.Fatalf("b: recall end %v, want none: it hosts no check", b.RecallEnd)
	}
}

func TestCampaignPlanDropsTheHeadroomWhenARecallCheckPushesAReplayPastItsStartBy(t *testing.T) {
	// The copy is ready at 18:00, so every run starts by 18:00 on 2 December.
	waves := []string{"-copy-ready", "2026-12-01T18:00:00Z", "-wave", "a=19h", "-wave", "b=30m"}
	if plan := runCampaignPlanOn(t, waves...); !plan.Headroom {
		t.Fatalf("headroom dropped with no recall check (missed %+v), want it kept: b's replay starts at 17:00", plan.HeadroomMissed)
	}
	// With the headroom step a ends at 16:00 and its check at 18:00, so b's replay would start at
	// 19:00; with none, a ends at 15:00, its check at 17:00, and b's replay starts at 18:00.
	plan := runCampaignPlanOn(t, append(slices.Clone(waves), "-recall-time", "2h", "-recall-copy", "prepared=a,b")...)
	if plan.Headroom || len(plan.HeadroomMissed) != 1 || plan.HeadroomMissed[0].Name != "b" || !plan.HeadroomMissed[0].ReplayStart.Equal(at(t, "2026-12-02T19:00:00Z")) {
		t.Fatalf("headroom=%v missed=%+v, want it dropped for b's replay at 19:00", plan.Headroom, plan.HeadroomMissed)
	}
	if b := planRun(t, plan, 2, "b"); !b.ReplayFits || !b.ReplayStart.Equal(at(t, "2026-12-02T18:00:00Z")) {
		t.Fatalf("b: replay %s fits %v, want 18:00, fitting, in the plan with no headroom step", b.ReplayStart, b.ReplayFits)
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
		{append(ready, "-wave", "a=1h", "-recall-time", "1h"), "-recall-copy"},
		{append(ready, "-wave", "a=1h", "-recall-time", "1h", "-recall-copy", "prepared=ghost"), "ghost"},
		{append(ready, "-wave", "a=1h", "-recall-copy", "prepared=a"), "-recall-time"},
		{append(ready, "-wave", "a=1h", "-places", "7"), "-places"},
		{append(ready, "-wave", "a=1h", "-places", "0"), "-places"},
		{append(ready, "-wave", "a=1h", "-copy", "aprime=ghost@2026-12-01T09:00:00Z"), "ghost"},
		{append(ready, "-wave", "a=1h", "-copy", "aprime=a@2026-11-30T09:00:00Z"), "-copy"},
		{append(ready, "-wave", "a=1h", "-copy", "aprime=a"), "-copy"},
		{append(ready, "-wave", "a=1h", "-move", "hd=a"), "-move"},
		{append(ready, "-wave", "a=1h", "-move", "hd=ghost@2026-12-01T09:00:00Z"), "ghost"},
		{append(ready, "-wave", "a=1h,b=1h", "-copy", "hd=a@2026-12-01T09:00:00Z", "-move", "hd=b@2026-12-01T09:00:00Z"), "hd"},
	} {
		args := append(append([]string{"-out", filepath.Join(t.TempDir(), "plan.json")}, testPlanSteps...), c.args...)
		if err := runCampaignPlan(args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: err = %v, want a refusal naming %s", c.args, err, c.want)
		}
	}
}
