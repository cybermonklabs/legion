package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hookedCampaignCluster is the fake namespace with a test's hooks: created after each Job the
// namespace took, statused after each status read, and fetched after each read of a Job's files.
type hookedCampaignCluster struct {
	*fakeCampaignCluster
	created  func(name string)
	statused func(name string)
	fetched  func(name, dir string)
}

func (h *hookedCampaignCluster) Create(ctx context.Context, name string, args []string) error {
	_, had := h.jobs[name]
	err := h.fakeCampaignCluster.Create(ctx, name, args)
	if _, has := h.jobs[name]; has && !had && h.created != nil {
		h.created(name)
	}
	return err
}

func (h *hookedCampaignCluster) Status(ctx context.Context, name string) (campaignJobStatus, error) {
	s, err := h.fakeCampaignCluster.Status(ctx, name)
	if err == nil && h.statused != nil && h.jobs[name] != nil {
		h.statused(name)
	}
	return s, err
}

func (h *hookedCampaignCluster) Fetch(ctx context.Context, name string, from, to time.Time, dir string) error {
	err := h.fakeCampaignCluster.Fetch(ctx, name, from, to, dir)
	if err == nil && h.fetched != nil {
		h.fetched(name, dir)
	}
	return err
}

// runOn runs the campaign as run does, in the namespace kube with the commands tools.
func (tc *testCampaign) runOn(kube campaignCluster, tools campaignTools, args ...string) error {
	tc.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testCampaignBound)
	defer cancel()
	return campaignCommand(ctx, args, campaignDeps{out: &tc.out, tools: tools, now: tc.clock.now, sleep: tc.clock.sleep,
		kube: func(campaignConfig) campaignCluster { return kube }})
}

// testClaimsUnderWay is the storage the other claims and every Job of f not ended claim, as f's
// quota counts it when it takes a Job.
func testClaimsUnderWay(f *fakeCampaignCluster) float64 {
	held := f.otherUsed
	for _, j := range f.jobs {
		if b, _ := j.claim(); !j.ended {
			held += b
		}
	}
	return held
}

// testGiB is a GiB in bytes.
const testGiB = 1 << 30

// testTightRoom is a namespace whose quota leaves the campaign 2,100 GiB beside 300 GiB of other
// claims: fewer first runs' least stores than wave 1's six places.
func testTightRoom(tc *testCampaign) {
	tc.cluster.storage, tc.cluster.otherUsed = 2400*testGiB, 300*testGiB
}

// testPlanRun is run i of the first wave of the campaign-plan file plan, each field as written.
func testPlanRun(t *testing.T, plan string, i int) map[string]json.RawMessage {
	t.Helper()
	var p struct {
		Waves []struct {
			Runs []map[string]json.RawMessage `json:"runs"`
		} `json:"waves"`
	}
	b, err := os.ReadFile(plan)
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil || len(p.Waves) == 0 || i >= len(p.Waves[0].Runs) {
		t.Fatalf("the plan %s holds no run %d (%v): %s", plan, i, err, b)
	}
	return p.Waves[0].Runs[i]
}

// A run is late for want of a place where no place with room for its store frees in time for its
// clone to be made and patched before its start-by, 24 hours after its copy was ready. The prepared
// copy froze 23 hours before it was read ready, and wave 1's five other ready runs, made first, hold
// the room for hours: prod-32 finds a place free beside them but no room for its least store, is
// never made, and goes to the next dump late for want of a place, not from its copy.
func TestCampaignMakesARunWithNoRoomForItsStoreInTimeLateForWantOfAPlace(t *testing.T) {
	slow := []string{"slow"}
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": slow, "large-48/first": slow, "n4-48-inrow/first": slow, "ep-32-cache/first": slow, "shared-64/first": slow})
	testTightRoom(tc)
	tc.cluster.frozenBefore = map[string]time.Duration{tableCopyPrepared: 23 * time.Hour}
	err := tc.run(tc.start...)
	st := tc.stateNow()
	j := jobOfState(st, "prod-32", shapeKindFirst)
	if j == nil || j.Dump != 1 {
		t.Fatalf("dump 1 holds no first run of prod-32 (%v): %v; it printed:\n%s", err, shapeJobs(st, 0), &tc.out)
	}
	var plan map[string]json.RawMessage
	for _, w := range st.Waves {
		if i := slices.IndexFunc(w.Runs, func(r campaignPlannedRun) bool { return r.Job == j.Name }); i >= 0 {
			plan = testPlanRun(t, w.Plan, w.Runs[i].PlanIndex)
		}
	}
	switch {
	case tc.cluster.jobs[j.Name] != nil || j.State != jobLate:
		t.Errorf("prod-32's first run is %s (made %t), want it late and never made: no room for its least store freed in time (the campaign ended with %v); it printed:\n%s",
			j.State, tc.cluster.jobs[j.Name] != nil, err, &tc.out)
	case string(plan["clone_fits"]) != "false" || string(plan["copy_fits"]) == "false":
		t.Errorf("prod-32's first run's plan reads clone_fits %s and copy_fits %s, want it late for want of a place, not from its copy", plan["clone_fits"], plan["copy_fits"])
	case tc.cluster.atOnce["1"] >= 6:
		t.Errorf("wave 1 ran %d runs at once, want a place free beside them", tc.cluster.atOnce["1"])
	}
}

// A case's second run goes to its cheapest first-run pass among its shapes with a verdict: with
// alone-32 failed and n4-48-inrow, at n4-48's price, late (its A' copy ready too long before any run
// of it could start), n4-48's second run starts on the same dump while n4-48-inrow's run is late.
func TestCampaignStartsASecondRunWhileAShapeAtItsPriceIsLate(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"fail"}})
	tc.cluster.frozenBefore = map[string]time.Duration{tableCopyAPrime: 25 * time.Hour}
	made, inrowLate := false, false
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		if j := tc.cluster.jobs[name]; j.role != campaignRoleShape || j.shape != "n4-48" || j.kind != shapeKindSecond {
			return
		}
		st, err := readCampaignState(tc.state)
		if err != nil {
			t.Fatal(err)
		}
		inrow := jobOfState(st, "n4-48-inrow", shapeKindFirst)
		if second := jobOfName(st, name); second.Dump == 1 {
			made, inrowLate = true, inrow != nil && inrow.Dump == 1 && inrow.State == jobLate
		}
	}}
	err := tc.runOn(kube, tc.tools, tc.start...)
	n4, _ := tc.table().shape("n4-48")
	inrow, _ := tc.table().shape("n4-48-inrow")
	if !made || !inrowLate || n4.Tier != inrow.Tier {
		t.Errorf("n4-48's second run was made on dump 1 %t, while n4-48-inrow, at the tier %s beside n4-48's %s, was late %t; want it made there while n4-48-inrow was late (the campaign ended with %v); it printed:\n%s",
			made, inrow.Tier, n4.Tier, inrowLate, err, &tc.out)
	}
}

// A run starts only where its least store fits the room: the storage the namespace's quota leaves
// less the other claims, and, while a pod-database run's wait is posted, no more than 2,052 GiB for
// all the campaign's Jobs together. A room that holds fewer first runs' stores than wave 1's places
// keeps the others waiting until a run ends: none is made without its store, none past the room.
func TestCampaignStartsARunOnlyWhereItsLeastStoreFitsTheRoom(t *testing.T) {
	for _, c := range []struct {
		name  string
		room  func(*testCampaign)
		limit float64
	}{
		{"the quota less the other claims", testTightRoom, 2400 * testGiB},
		{"the cap while a pod-database run waits", func(tc *testCampaign) {
			tc.start = append(tc.start, "-campaign-storage-cap", "2052Gi", "-campaign-storage-cap-source", "dispatch://example/comment/pod-database-run-waits")
		}, 2052 * testGiB},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			c.room(tc)
			most := 0.0
			kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(string) { most = max(most, testClaimsUnderWay(tc.cluster)) }}
			if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			for _, j := range tc.stateNow().Jobs {
				if made := tc.cluster.jobs[j.Name]; j.Role == campaignRoleShape && made != nil && (j.Store == nil || argAfter(made.args, "--hub-claim-bytes") == "") {
					t.Errorf("%s's %s run was made with no store of its own (%+v), want it made only once its least store fits", j.Shape, j.Kind, j.Store)
				}
			}
			if most > c.limit || tc.cluster.atOnce["1"] >= 6 {
				t.Errorf("the campaign's Jobs held %.0f GiB at most and wave 1 ran %d runs at once, want %.0f GiB at most and fewer runs than its six places, the others waiting for room",
					most/testGiB, tc.cluster.atOnce["1"], c.limit/testGiB)
			}
		})
	}
}

// A run whose room holds less than its full store says so when it is made, before its measured
// step ends and so before its step 4, naming the store it took and its full store; its record keeps
// that store, cut.
func TestCampaignSaysBeforeStepFourThatARunTakesLessThanItsFullStore(t *testing.T) {
	tc := newTestCampaign(t, nil)
	testTightRoom(tc)
	measuredAt := map[string]int{}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, statused: func(name string) {
		if _, seen := measuredAt[name]; !seen && tc.cluster.jobs[name].role == campaignRoleShape && tc.cluster.jobs[name].measured() {
			measuredAt[name] = tc.out.Len()
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	out := tc.out.String()
	cut := 0
	for _, j := range tc.stateNow().Jobs {
		if j.Role != campaignRoleShape || j.Store == nil || !j.Store.Cut {
			continue
		}
		cut++
		said, at := -1, 0
		for _, line := range strings.SplitAfter(out, "\n") {
			if strings.Contains(line, j.Name) && strings.Contains(line, fmt.Sprintf("%.0f", j.Store.Bytes)) && strings.Contains(line, fmt.Sprintf("%.0f", j.Store.FullBytes)) {
				said = at
				break
			}
			at += len(line)
		}
		measured, ok := measuredAt[j.Name]
		if said < 0 || !ok || said >= measured {
			t.Errorf("the run %s took %.0f of its full %.0f bytes a replica, said at %d of the output and measured at %d (%t), want it said before its measured step ended; it printed:\n%s",
				j.Name, j.Store.Bytes, j.Store.FullBytes, said, measured, ok, out)
		}
		var rec struct {
			HubStore *campaignRunStore `json:"hub_store"`
		}
		b, err := os.ReadFile(filepath.Join(j.Dir, shapeRunRecordFile))
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err != nil || rec.HubStore == nil || !rec.HubStore.Cut || rec.HubStore.Bytes != j.Store.Bytes || !(rec.HubStore.Step4S < rec.HubStore.FullS) {
			t.Errorf("the run %s's %s keeps the hub store %+v (%v), want its cut store %+v", j.Name, shapeRunRecordFile, rec.HubStore, err, j.Store)
		}
	}
	if cut == 0 {
		t.Errorf("no run took less than its full store, though the room holds fewer full stores than places")
	}
}

// The room is read before each start: the quota raised once the first run was made is the room of
// the prepared copy's runs made at the next poll, which take their full stores, while the first
// took the least the old quota held.
func TestCampaignReadsTheRoomBeforeEachStart(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.cluster.storage = 600 * testGiB
	first := ""
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		if first == "" && tc.cluster.jobs[name].role == campaignRoleShape {
			first, tc.cluster.storage = name, 100<<40
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	next := tc.cluster.jobs[first].createdAt.Add(parseTestDuration(argAfter(tc.start, "-poll")))
	runs := 0
	for _, j := range st.Jobs {
		if cp, _ := (&campaign{table: tc.table()}).copyOf(st.Dumps[0], j.Shape); j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 || cp.Key != tableCopyPrepared {
			continue
		}
		runs++
		made := tc.cluster.jobs[j.Name].createdAt
		switch {
		case j.Name == first && (j.Store == nil || !j.Store.Cut):
			t.Errorf("%s's first run, made in a room of 600 GiB, took the store %+v, want the least that room held", j.Shape, j.Store)
		case j.Name != first && (!made.Equal(next) || j.Store == nil || j.Store.Cut):
			t.Errorf("%s's first run was made at %s with the store %+v, want it made at the next poll, %s, its full store sized on the raised quota", j.Shape, made, j.Store, next)
		}
	}
	if runs != 5 {
		t.Errorf("the prepared copy's wave 1 ran %d runs, want 5", runs)
	}
}

// With the A' copy and the move to Hyperdisk ending well after the prepared copy is ready, the move
// starts at the prepared copy's freeze and each of the prepared copy's runs is cloned at its ready
// time: both at the poll that read the prepared copy ready, not a poll later.
func TestCampaignClonesAndMovesAtThePollThatReadsThePreparedCopyReady(t *testing.T) {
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

// The shared case acts on its verdicts as they come: its second run and both its controls start
// while runs of wave 1 are still in their later steps (two of them there for 80 status reads).
func TestCampaignStartsTheSharedCasesSecondRunAndControlsWhileAWaveRunIsInStepFour(t *testing.T) {
	long := []string{"last-ends-after-measured"}
	tc := newTestCampaign(t, map[string][]string{"large-48/first": long, "shared-64/first": long})
	during := map[shapeRunKind]bool{}
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		j := tc.cluster.jobs[name]
		if j.role != campaignRoleShape || j.shape != "prod-32" || j.kind == shapeKindFirst {
			return
		}
		// The fake's runner is in its later steps from its measured step's end, once it no longer
		// pauses, until its Job ends.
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

// The dry run's recall part alone makes one seed copy, marked and frozen: its prepare.json shows the
// guard refusing it before its mark and passing it after, the mark made on its instance, and its
// frozen_at, which its check takes. A copy whose record lacks any of them fails that dry run with
// its check never run.
func TestCampaignDryRunsTheRecallPartOnlyOnAMarkedFrozenCopy(t *testing.T) {
	recallOnly := func(t *testing.T, change func(rec map[string]any)) (*testCampaign, error) {
		tc := newTestCampaign(t, nil)
		tc.start = append(testDryRunStart(tc.start), "-recall-only", "-recall-value", "window_rows=500")
		kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
			if change == nil || tc.cluster.jobs[name].role != campaignRolePrepare {
				return
			}
			path := filepath.Join(dir, "prepare.json")
			rec := map[string]any{}
			b, err := os.ReadFile(path)
			if err == nil {
				err = json.Unmarshal(b, &rec)
			}
			if err == nil {
				change(rec)
				b, err = json.Marshal(rec)
			}
			if err == nil {
				err = os.WriteFile(path, b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}}
		return tc, tc.runOn(kube, tc.tools, tc.start...)
	}
	recallJobs := func(tc *testCampaign) []*fakeCampaignJob {
		return slices.DeleteFunc(slices.Collect(maps.Values(tc.cluster.jobs)), func(j *fakeCampaignJob) bool { return j.role != campaignRoleRecall })
	}
	tc, err := recallOnly(t, nil)
	if err != nil {
		t.Fatalf("the recall part's dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	var rec struct {
		FrozenAt    *time.Time `json:"frozen_at"`
		GuardBefore string     `json:"guard_before"`
		GuardAfter  string     `json:"guard_after"`
		Mark        *struct {
			Instance string `json:"instance"`
		} `json:"mark"`
	}
	b, err := os.ReadFile(filepath.Join(jobOfName(tc.stateNow(), cp.Job).Dir, "prepare.json"))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if jobs := recallJobs(tc); err != nil || len(jobs) != 1 || rec.Mark == nil || rec.Mark.Instance != cp.Instance || rec.GuardBefore != "refused" || rec.GuardAfter != "passed" ||
		cp.FrozenAt == nil || rec.FrozenAt == nil || !cp.FrozenAt.Equal(*rec.FrozenAt) || !slices.Contains(checkArgs(jobs[0].args, "--check-arg"), "frozen_at="+cp.FrozenAt.UTC().Format(time.RFC3339Nano)) {
		t.Errorf("the recall part's copy %+v, of the record %s (%v), ran its check %d times, want once, on a copy marked on its instance, guarded before and after, and frozen, its frozen_at passed",
			cp, b, err, len(recallJobs(tc)))
	}
	for _, c := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"a guard that passed it before its mark", func(r map[string]any) { r["guard_before"] = "passed" }},
		{"a guard that refused it after its mark", func(r map[string]any) { r["guard_after"] = "refused" }},
		{"no mark", func(r map[string]any) { r["mark"] = nil }},
		{"a mark on another instance", func(r map[string]any) {
			r["mark"] = map[string]any{"sha256": strings.Repeat("b", 64), "instance": "example-scratch-other"}
		}},
		{"no frozen_at", func(r map[string]any) { r["finished_at"], r["frozen_at"] = r["frozen_at"], nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc, err := recallOnly(t, c.change)
			if err == nil || len(recallJobs(tc)) != 0 {
				t.Errorf("the recall part's dry run on a copy with %s ended with %v and ran its check %d times, want it failed before its check; it printed:\n%s", c.name, err, len(recallJobs(tc)), &tc.out)
			}
		})
	}
}

// Each Job the campaign makes, a copy's or a run's, takes a deadline that outlasts the life of the
// instance it makes, its --delete-after, and cluster.sh run-job is given that deadline; a
// -job-deadline that does not outlast an instance's life is refused before the first create.
func TestCampaignGivesEachJobADeadlineThatOutlastsItsInstance(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its first run's create; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	deadline := time.Duration(st.Config.JobDeadline)
	var run string
	roles := map[string]bool{}
	for name, j := range tc.cluster.jobs {
		after, err := time.Parse(time.RFC3339, argAfter(j.args, "--delete-after"))
		if err != nil {
			continue
		}
		roles[j.role] = true
		if j.role == campaignRoleShape {
			run = name
		}
		if !j.createdAt.Add(deadline).After(after) {
			t.Errorf("the %s Job %s, made at %s, takes the deadline %s, which ends before its instance's --delete-after %s", j.role, name, j.createdAt, deadline, after)
		}
	}
	if !roles[campaignRolePrepare] || !roles[campaignRoleShape] {
		t.Fatalf("the campaign made Jobs of the roles %v, want a copy's and a run's", roles)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "cluster.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\nprintf '%s\\n' \"$@\" >\"$0.args\"\nwhile [ $# -gt 0 ] && [ \"$1\" != --name ]; do shift; done\necho \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := st.Config
	cfg.ClusterSh = script
	if err := (kubeCampaignCluster{cfg: cfg, dir: dir}).Create(context.Background(), run, tc.cluster.jobs[run].args); err != nil {
		t.Fatal(err)
	}
	if given, err := os.ReadFile(script + ".args"); err != nil || !strings.Contains(string(given), "--active-deadline-seconds\n"+strconv.FormatInt(int64(deadline.Seconds()), 10)+"\n") {
		t.Errorf("cluster.sh run-job was given %q (%v), want the deadline %s as --active-deadline-seconds", given, err, deadline)
	}
	short := newTestCampaign(t, nil)
	short.start = append(short.start, "-job-deadline", (campaignDeleteAfter - time.Hour).String())
	if err := short.run(short.start...); err == nil || !strings.Contains(err.Error(), "-job-deadline") || len(short.cluster.creates) != 0 {
		t.Errorf("a campaign with -job-deadline %s, shorter than an instance's life, ended with %v and made %v, want it refused naming -job-deadline before any create",
			campaignDeleteAfter-time.Hour, err, short.cluster.creates)
	}
}

// The dry run posts spans, not single times: each step of the move to Hyperdisk (derive.json's
// steps) and of each run's clone and patch (shape.json's steps) is posted by name with its start
// and its end.
func TestCampaignDryRunPostsEachStepOfTheMoveAndOfEachCloneWithItsStartAndEnd(t *testing.T) {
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

// neighbourPostTools are the campaign's commands, whose neighbour-cpu writes its comparison's
// Markdown beside its -out, as loadgen neighbour-cpu does, naming the run's directory.
type neighbourPostTools struct{ *fakeCampaignTools }

func (n neighbourPostTools) Loadgen(ctx context.Context, args []string) (int, error) {
	code, err := n.fakeCampaignTools.Loadgen(ctx, args)
	if err == nil && code == 0 && args[0] == "neighbour-cpu" {
		out := argAfter(args, "-out")
		md := "| Item | Measured | Target |\n| --- | ---: | ---: |\n| CPU, " + filepath.Base(filepath.Dir(out)) + " | 1.02 | 1.00 |\n"
		err = os.WriteFile(strings.TrimSuffix(out, ".json")+".md", []byte(md), 0o644)
	}
	return code, err
}

// Each shared run's result posts its neighbour comparison, the neighbour-cpu.md neighbour-cpu writes
// beside its neighbour-cpu.json, which c-shapes checks item by item.
func TestCampaignPostsEachSharedRunsNeighbourComparison(t *testing.T) {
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

// -ten-times-steps takes a copy's record of each step's start and end, as prepare.json's steps give
// them. The ten-times copy's own copy.json times the copy as a whole, its started_at and
// finished_at, and no step: it is refused before the first create, the refusal naming the fields
// of each step the record needs.
func TestCampaignRefusesATenTimesRecordThatTimesNoStepNamingTheFormItNeeds(t *testing.T) {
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
