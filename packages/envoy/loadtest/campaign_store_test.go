package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignMakesARunWithNoRoomForItsStoreInTimeLateForWantOfAPlace(t *testing.T) {
	t.Parallel()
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

func TestCampaignStartsASecondRunWhileAShapeAtItsPriceIsLate(t *testing.T) {
	t.Parallel()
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

func TestCampaignStartsARunOnlyWhereItsLeastStoreFitsTheRoom(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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

func TestCampaignSaysBeforeStepFourThatARunTakesLessThanItsFullStore(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	testTightRoom(tc)
	tc.start = append(tc.start, "-cold-read-rate", "7.5e8")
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

func TestCampaignReadsTheRoomBeforeEachStart(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	const quota = 4800 * testGiB
	tc.cluster.storage, tc.cluster.otherUsed = quota, 300*testGiB
	tc.start = append(tc.start, "-cold-read-rate", "7.5e8")
	first, second := "", ""
	heldAtSecond, quotaAtSecond := 0.0, 0.0
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		if tc.cluster.jobs[name].role != campaignRoleShape {
			return
		}
		switch held := testClaimsUnderWay(tc.cluster); {
		case first == "":
			first, tc.cluster.storage = name, held+552*testGiB
		case second == "":
			second, heldAtSecond, quotaAtSecond = name, held, tc.cluster.storage
			tc.cluster.storage = quota
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	one, two := jobOfName(st, first), jobOfName(st, second)
	if one == nil || two == nil || one.Shape != "alone-32" || two.Shape != "large-48" {
		t.Fatalf("the campaign started %q then %q, want alone-32's first run then large-48's, the two cheapest of wave 1 whose stores the sizes below are taken from; it printed:\n%s",
			first, second, &tc.out)
	}
	if made, next := tc.cluster.jobs[first].createdAt, tc.cluster.jobs[second].createdAt; !made.Equal(next) {
		t.Fatalf("large-48's first run was made at %s, not beside alone-32's at %s: this scenario holds no second start that reads the quota that alone-32's start changed", next, made)
	}
	if heldAtSecond+60*testGiB != quotaAtSecond {
		t.Errorf("with large-48's first run made, the namespace's hub claims held %.0f GiB beside two 30 GiB private recall reservations of the %.0f GiB quota that alone-32's start left, want its store to take the 492 GiB left after those reservations and no more",
			heldAtSecond/testGiB, quotaAtSecond/testGiB)
	}
	for _, want := range []struct {
		j     *campaignJob
		room  float64
		step4 float64
		cut   bool
	}{
		{one, 615 * testGiB, 9600, false},
		{two, 492 * testGiB, 3600, true},
	} {
		j := want.j
		if j.Store == nil {
			t.Errorf("%s's first run took no store, want %.0f GiB of the room", j.Shape, want.room/testGiB)
			continue
		}
		claimed, claims := tc.cluster.jobs[j.Name].claim()
		if j.Store.RoomBytes != want.room || j.Store.Step4S != want.step4 || j.Store.Cut != want.cut ||
			claimed != want.room || claims != campaignHubReplicas || argAfter(tc.cluster.jobs[j.Name].args, "--hub-claim-bytes") != fmt.Sprint(j.Store.ClaimBytes) {
			t.Errorf("%s's first run stored %+v and its Job claims %.0f GiB in %d claims, want %.0f GiB in %d for %g s of step 4 (cut %t), its stored claim bytes given to the Job",
				j.Shape, j.Store, claimed/testGiB, claims, want.room/testGiB, campaignHubReplicas, want.step4, want.cut)
		}
	}
	runs := 0
	table := tc.table()
	for _, j := range st.Jobs {
		if cp, _ := (&campaign{table: table}).copyOf(st.Dumps[0], j.Shape); j.Role != campaignRoleShape || j.Dump != 1 || j.Wave != 1 || cp.Key != tableCopyPrepared {
			continue
		}
		runs++
		switch {
		case tc.cluster.jobs[j.Name] == nil || j.Store == nil:
			t.Errorf("%s's first run was not made (store %+v), want every prepared-copy run of wave 1 made once the quota holds its store", j.Shape, j.Store)
		case j.Name != second && j.Store.Cut:
			t.Errorf("%s's first run took the cut store %+v, want its full store: the room it read holds it", j.Shape, j.Store)
		}
	}
	if runs != 5 {
		t.Errorf("the prepared copy's wave 1 ran %d runs, want 5", runs)
	}
}

func TestCampaignDryRunGoesOnPastAStreamThatShrankOrWasReadOnce(t *testing.T) {
	t.Parallel()
	const small, limit = 256 << 20, 6 * testGiB
	stream := func(name string, growth any, maxBytes float64) any {
		return map[string]any{"stream": name, "replicas": 3, "growth_bytes_per_hour": growth, "max_bytes": maxBytes, "discard": "old"}
	}
	dry := func(t *testing.T, streams func(shape string, usual []any) []any) (*testCampaign, error) {
		t.Helper()
		tc := newTestCampaign(t, nil)
		tc.start = testDryRunStart(tc.start)
		kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, dir string) {
			if j := tc.cluster.jobs[name]; j.role == campaignRoleShape {
				hub := testHubStreams(testHubGrowth)
				hub["streams"] = streams(j.shape, hub["streams"].([]any))
				if err := writeIndentedJSON(filepath.Join(dir, campaignHubStoreFile), hub); err != nil {
					t.Fatal(err)
				}
			}
		}}
		return tc, tc.runOn(kube, tc.tools, tc.start...)
	}
	tc, err := dry(t, func(shape string, usual []any) []any {
		here, elsewhere := any(nil), any(small)
		if shape == "alone-32" {
			here, elsewhere = elsewhere, here
		}
		return append(usual, stream("shrank", -5<<20, -1), stream("read-once", nil, limit), stream("read-once-unlimited", nil, -1),
			stream("alone-32-measured", here, limit), stream("others-measured", elsewhere, limit))
	})
	if err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}

	growth := filepath.Join(tc.state, campaignHubGrowthFile)
	posted, _, err := readStepFile[struct {
		Streams []struct {
			Stream     string   `json:"stream"`
			Growth     *float64 `json:"growth_bytes_per_hour"`
			Unmeasured bool     `json:"unmeasured"`
		} `json:"streams"`
	}](growth, "hub growth", "a hub-growth.json", false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"revisions": testHubGrowth / 10, "events": testHubGrowth, "shrank": 0, "alone-32-measured": small, "others-measured": small}
	for _, s := range posted.Streams {
		largest, measured := want[s.Stream]
		switch {
		case !measured && (s.Growth != nil || !s.Unmeasured):
			t.Errorf("the dry run posted %s, which each run read once, as measured", s.Stream)
		case measured && (s.Growth == nil || s.Unmeasured || *s.Growth != largest):
			t.Errorf("the dry run posted %s as unmeasured %t or with another growth than %.0f B/h, the largest a run measured", s.Stream, s.Unmeasured, largest)
		}
	}
	if len(posted.Streams) != len(want)+2 {
		t.Errorf("the dry run posted %d streams, want the %d measured and the 2 that every run read once", len(posted.Streams), len(want))
	}
	stores, _, err := readStepFile[struct {
		First []struct {
			Full []struct {
				Stream     string `json:"stream"`
				Unmeasured bool   `json:"unmeasured"`
			} `json:"full"`
		} `json:"first_runs"`
	}](filepath.Join(tc.state, "dry-run-stores.json"), "stores", "the dry run's stores", false)
	if err != nil || len(stores.First) == 0 {
		t.Fatalf("the dry run posted the stores %+v (%v), want each first run's", stores, err)
	}
	for _, s := range stores.First[0].Full {
		if s.Unmeasured != strings.HasPrefix(s.Stream, "read-once") {
			t.Errorf("the dry run's stores mark %s unmeasured %t", s.Stream, s.Unmeasured)
		}
	}

	counted := func(growth string) (*testCampaign, error) {
		run := newTestCampaign(t, nil)
		run.start = append(dropFlags(run.start, "-hub-growth"), "-hub-growth", growth)
		run.cluster.crashWhen = func(st *campaignState) bool {
			j := jobOfState(st, "prod-32", shapeKindFirst)
			return j != nil && j.Store != nil
		}
		return run, run.run(run.start...)
	}
	alone := filepath.Join(jobOfState(tc.stateNow(), "alone-32", shapeKindFirst).Dir, campaignHubStoreFile)
	for _, from := range []struct {
		file                 string
		unmeasured, measured float64
	}{{growth, 1, 2}, {alone, 2, 1}} {
		if run, err := counted(from.file); err == nil || !strings.Contains(err.Error(), "read-once-unlimited") || !strings.Contains(err.Error(), "max_bytes") || len(run.cluster.creates) != 0 {
			t.Errorf("the campaign given %s, with a stream of neither a growth nor a limit, ended with %v and made %v, want it refused, naming the stream, before its first create", from.file, err, run.cluster.creates)
		}
		hub, _, err := readStepFile[map[string]any](from.file, "hub growth", "a hub growth", false)
		if err != nil {
			t.Fatal(err)
		}
		hub["streams"] = slices.DeleteFunc(hub["streams"].([]any), func(s any) bool { return s.(map[string]any)["stream"] == "read-once-unlimited" })
		limited := filepath.Join(t.TempDir(), campaignHubGrowthFile)
		if err := writeIndentedJSON(limited, hub); err != nil {
			t.Fatal(err)
		}
		run, err := counted(limited)
		if !errors.Is(err, errFakeCampaignCrash) {
			t.Fatalf("the campaign given %s ended with %v before prod-32's first run was made; it printed:\n%s", from.file, err, &run.out)
		}
		store := jobOfState(run.stateNow(), "prod-32", shapeKindFirst).Store
		hours := (store.BeforeStep4S + store.Step4S) / time.Hour.Seconds()
		if bytes := 10*testGiB + testHubGrowth*hours + small*hours*from.measured + limit*from.unmeasured; store.Bytes < bytes-1 || store.Bytes > bytes+1 {
			t.Errorf("given %s, prod-32's first run takes %.0f bytes over %g h, want %.0f: nothing for the stream that shrank and the whole limit of each stream read once",
				from.file, store.Bytes, hours, bytes)
		}
	}

	none, err := dry(t, func(shape string, usual []any) []any {
		if shape == "alone-32" {
			return []any{stream("read-once", nil, limit)}
		}
		return usual
	})
	if err == nil || !strings.Contains(err.Error(), "measured no hub store growth") || !strings.Contains(err.Error(), jobOfState(none.stateNow(), "alone-32", shapeKindFirst).Name) {
		t.Errorf("the dry run whose alone-32 run read each stream once ended with %v, want its failure naming the run", err)
	}
}
