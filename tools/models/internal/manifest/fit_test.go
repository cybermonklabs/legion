package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agentsessionDeep is the agentsession entry with its inductive stage and its deep bounds, whose
// figures these tests hold; its model files need not exist, so it is read without validation.
func agentsessionDeep(t *testing.T, edit func(entry map[string]any)) Model {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), Path))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Models []map[string]any }
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, entry := range catalog.Models {
		if entry["id"] != "agentsession" {
			continue
		}
		if edit != nil {
			edit(entry)
		}
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		m, err := ModelOf(data)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	t.Fatal("the manifest has no agentsession entry")
	return Model{}
}

func deepBounds(entry map[string]any, stage string) map[string]any {
	return entry["depths"].(map[string]any)["deep"].(map[string]any)[stage].(map[string]any)
}

func fixtureModel(t *testing.T, f *fixture) Model {
	t.Helper()
	data, err := json.Marshal(f.model)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ModelOf(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFitChargesEachWitnessShardASeparateSlot(t *testing.T) {
	m := agentsessionDeep(t, nil)
	m.Faults = nil
	m.Properties = []Property{{Name: "seen", Kind: "witness"}}
	depth := m.Depths["ci"]
	if got := depth.Simulate.WitnessShards; got != 4 {
		t.Fatalf("agentsession CI witness shards = %d, want 4", got)
	}
	depth.Simulate.SimulateTimeout = time.Minute
	for jobs, want := range map[int]time.Duration{
		1: 4 * time.Minute, 2: 2 * time.Minute, 4: time.Minute,
	} {
		if got := WorstCase(m, "ci", []string{"simulate"}, jobs); got != want {
			t.Errorf("witness shards with %d jobs cost %s, want %s", jobs, got, want)
		}
	}
}

func TestWitnessShardSeedSpacingAndBounds(t *testing.T) {
	for i, want := range []uint64{0x51a7, 0x100000051a7, 0x200000051a7, 0x300000051a7} {
		if got, ok := WitnessShardSeed(0x51a7, uint64(i)); !ok || got != want {
			t.Errorf("shard %d seed = %#x, %t; want %#x", i, got, ok, want)
		}
	}
	const last = ^uint64(0)
	if got, ok := WitnessShardSeed(last-(1<<40), 1); !ok || got != last {
		t.Fatalf("largest valid result = %#x, %t; want %#x", got, ok, last)
	}
	if _, ok := WitnessShardSeed(last-(1<<40)+1, 1); ok {
		t.Fatal("witness shard seed overflow was accepted")
	}
	f := newFixture(t)
	sim := f.depth("ci")["simulate"].(fields)
	sim["samples"], sim["witness_shards"], sim["seed"] = 10000, 4, "0xffffffffffffffff"
	f.refused("depths.ci.simulate.seed", "would overflow uint64")
}

// With A16's turn-ending property and scripted faults (5e6ab02bc5c), the serial
// schedule takes 642 minutes; four slots fit in 273 minutes plus setup.
func TestFitReplacesSerialCap(t *testing.T) {
	m := agentsessionDeep(t, nil)
	if serial := FitAt(m, "deep", "", HostedRunner, 1); serial.WorstMinutes != 642 {
		t.Fatalf("W(1), the serial sum = %v minutes, want 642", serial.WorstMinutes)
	}
	if got, want := Fit(m, "deep", "", HostedRunner), (FitResult{Jobs: 4, WorstMinutes: 273, HeapGiB: 10.5, Fits: true}); got != want {
		t.Fatalf("Fit = %+v, want %+v", got, want)
	}
	// Without simulation TLC runs the hold, the witness and the fault: 120 minutes each, 360 in
	// series, above a 350-minute serial cap; the schedule runs the hold and the witness side by side.
	f := newFixture(t)
	delete(f.depth("deep"), "simulate")
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "120m", "witness": "120m", "fault": "120m", "transpile": "1s"}
	f.valid(1)
	if got := Fit(fixtureModel(t, f), "deep", "", HostedRunner); !got.Fits || got.Jobs != 4 || got.WorstMinutes >= 360 {
		t.Fatalf("Fit = %+v, want a fit at --jobs 4 well inside the 360 serial minutes", got)
	}
}

// A16's turn-ending property and scripted faults (5e6ab02bc5c) change the worst schedule
// at 30 minutes per simulation to 370 minutes; with 15 minutes of setup it still cannot fit.
func TestFitRefusesOversizedLeg(t *testing.T) {
	m := agentsessionDeep(t, func(entry map[string]any) { deepBounds(entry, "simulate")["timeout"] = "30m" })
	if at := FitAt(m, "deep", "", HostedRunner, 4); at.WorstMinutes != 370 || at.Fits {
		t.Fatalf("FitAt(4) = %+v, want W 370 and no fit", at)
	}
	got := Fit(m, "deep", "", HostedRunner)
	if got.Fits || got.Jobs != 0 || !strings.Contains(got.Reason, "at --jobs 4, the time term: 385 of 288 minutes") {
		t.Fatalf("Fit = %+v, want no fit, naming the time term and 385 of 288 minutes", got)
	}
	for _, jobs := range []int{3, 2, 1} {
		if at := FitAt(m, "deep", "", HostedRunner, jobs); at.Fits || !strings.Contains(at.Reason, "the time term") {
			t.Fatalf("FitAt(%d) = %+v, want the time term to break", jobs, at)
		}
	}
	// validate refuses a leg that fits at no --jobs with Fit's reason.
	f := newFixture(t)
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "280m", "transpile": "1s"}
	reason := Fit(fixtureModel(t, f), "deep", "", HostedRunner).Reason
	if !strings.Contains(reason, "the time term") {
		t.Fatalf("reason = %q, want the time term", reason)
	}
	f.refused("depths.deep", reason)
}

// H(J) comes from the same schedule as W(J): the heaps of the JVMs that run at once.
func TestFitMemoryFromTheSchedule(t *testing.T) {
	m := agentsessionDeep(t, nil)
	for jobs, want := range map[int]float64{4: 10.5, 3: 9.25, 2: 6.25, 1: 6.25} {
		if got := FitAt(m, "deep", "", HostedRunner, jobs).HeapGiB; got != want {
			t.Errorf("H(%d) = %v GiB, want %v", jobs, got, want)
		}
		// Two TLC runs and the transpile server at J = 4; one TLC run and the server at every J.
		if got := legSpan(m, "deep", "", jobs, 4).peakHeap; got != want+2 {
			t.Errorf("H(%d) with the transpile server at 4G = %v GiB, want %v", jobs, got, want+2)
		}
	}
	big := agentsessionDeep(t, func(entry map[string]any) { deepBounds(entry, "exhaustive")["heap"] = "6G" })
	if at := FitAt(big, "deep", "", HostedRunner, 4); at.HeapGiB != 14.5 || at.Fits {
		t.Fatalf("FitAt(4) with a 6G TLC heap = %+v, want 14.5 GiB and no fit", at)
	}
	got := Fit(big, "deep", "", HostedRunner)
	if got.Fits || !strings.Contains(got.Reason, "at --jobs 4, the memory term: 15.5 of 14 GiB") || !strings.Contains(got.Reason, "at --jobs 3, the time term") {
		t.Fatalf("Fit with a 6G TLC heap = %+v, want memory named at --jobs 4 and time at --jobs 3", got)
	}
}

// The repository's models at the base fit the hosted runner; each figure is the schedule's.
func TestFitExistingModels(t *testing.T) {
	catalog, err := Load(t.Context(), repositoryRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]FitResult{
		"fixture": {Jobs: 4, WorstMinutes: 152, HeapGiB: 10.5, Fits: true},
		"airlock": {Jobs: 4, WorstMinutes: 208, HeapGiB: 0, Fits: true},
	}
	for _, m := range catalog.Models() {
		w, ok := want[m.ID]
		if !ok {
			continue
		}
		if got := Fit(m, "deep", "", HostedRunner); got != w {
			t.Errorf("%s: Fit = %+v, want %+v", m.ID, got, w)
		}
		delete(want, m.ID)
	}
	if len(want) != 0 {
		t.Fatalf("models not in the manifest: %v", want)
	}
}

func TestFitChargesResidentTranspilerOnlyWhereItCanStay(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["exhaustive"].(fields)["heap"] = "12G"
	f.depth("deep")["exhaustive"].(fields)["workers"] = 2
	m := fixtureModel(t, f)
	fit := FitAt(m, "deep", "", HostedRunner, 2)
	if !fit.Fits || fit.HeapGiB != 12.25 {
		t.Fatalf("isolated: %+v, want fit with 12.25 GiB peak", fit)
	}
	resident := spanWithTranspiler(m, "deep", nil, m.Properties, 2, TranspileHeapGiB, false)
	if resident.peakHeap != 14.25 || resident.peakHeap <= checkerHeapLimit(HostedRunner) {
		t.Fatalf("resident control: %.2f GiB, want 14.25 GiB and no fit", resident.peakHeap)
	}
}

// Each leg is checked against the hosted runner's limits on its own.
func TestFitJudgesEachDeepLeg(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	f.model["faults"] = []fields{}
	deep := f.depth("deep")
	deep["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	timeouts := fields{"hold": "100m", "witness": "100m", "transpile": "1m"}
	deep["exhaustive"].(fields)["timeouts"] = timeouts
	model := f.load().Models()[0]
	quint, goTests := Fit(model, "deep", "quint", HostedRunner), Fit(model, "deep", "go", HostedRunner)
	if !quint.Fits || !goTests.Fits || quint.WorstMinutes <= 100 || goTests.WorstMinutes >= 100 {
		t.Fatalf("legs: quint %+v, go %+v; want both to fit, with TLC checks in the Quint leg alone", quint, goTests)
	}
	timeouts["hold"] = "400m"
	f.refused("depths.deep.legs[0]", "at --jobs 4, the time term")
}

func TestDeepLegsPartitionPropertiesOfSharedSearchStages(t *testing.T) {
	f := newFixture(t)
	legs := []fields{
		{"name": "safety", "stages": []string{"typecheck", "simulate", "exhaustive"}, "properties": []string{"mutex"}},
		{"name": "witness", "stages": []string{"simulate", "exhaustive"}, "properties": []string{"bothEntered"}},
	}
	f.depth("deep")["legs"] = legs
	f.valid(1)
	legs[1]["properties"] = []string{"mutex"}
	f.refused("depths.deep.legs[1].properties", "already assigned")
	legs[1]["properties"] = []string{"bothEntered"}
	legs[1]["stages"] = []string{"exhaustive"}
	f.refused("depths.deep.legs[1].stages", "simulate decides bothEntered")
	legs[1]["stages"] = []string{"simulate", "exhaustive"}
	legs[1]["properties"] = []string{"absent"}
	f.refused("depths.deep.legs[1].properties", "not checked at deep")
}

// A Lean model fuzzes only the targets of the Go tests whose properties deep checks.
func TestFitCountsFuzzOnlyForTargetsDeepChecks(t *testing.T) {
	f := newFixture(t)
	m := f.addLean()
	a := f.addGo(m, "fuzzed")
	a["fuzz"] = "FuzzReplay"
	f.addGo(m, "plain")
	addComparison(m, "hidden", "fuzzed")
	m["properties"].([]fields)[1]["depths"] = []string{"ci"}
	addComparison(m, "visible", "plain")
	depth(m, "ci")["fuzz"] = "1s"
	depth(m, "deep")["fuzz"] = "351m"
	f.valid(2)
	delete(m["properties"].([]fields)[1], "depths")
	f.refused("depths.deep", "at --jobs 4, the time term", "models[1] (lean)")
}

// A check's own timeout replaces its kind's bound in the schedule.
func TestFitTakesAPerRunTimeoutInPlaceOfItsKindBound(t *testing.T) {
	f := newFixture(t)
	deep := f.depth("deep")
	delete(deep, "simulate") // Without simulation, TLC runs the witness and the fault as well as the hold.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "300m", "fault": "100m", "transpile": "1s"}
	f.refused("depths.deep", "at --jobs 4, the time term")
	f.prop(1)["timeout"] = "10m"
	f.valid(1)
	f.fault()["timeout"] = "300m"
	f.refused("depths.deep", "at --jobs 4, the time term")
}

// The transpile of an entry is one command however many checks read it, and a fault patches a
// tree of its own, so the schedule runs one transpile for each entry and one for each fault.
func TestWorstCaseRunsOneTranspilePerEntryAndFault(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.write(fixtureDir+"/bounds.qnt", "module safety { invariant mutex = true val bothEntered = false }\nmodule live { temporal live = always(true) }\n")
	ex := f.depth("deep")["exhaustive"].(fields)
	ex["main"], ex["module"], ex["temporal_module"] = "bounds.qnt", "safety", "live"
	f.fault()["violates"] = "live"
	deep := f.depth("deep")
	delete(deep, "simulate")
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "temporal": "1m", "fault": "1m", "transpile": "10s"}
	// Four checks of a minute each; three transpiles: the safety entry, the live entry and the
	// fault's patched tree.
	if got := WorstCase(f.load().Models()[0], "deep", []string{"exhaustive"}, 1); got != 4*time.Minute+30*time.Second {
		t.Fatalf("worst case = %s, want 4m30s", got)
	}
}

// A Job's deadline reads WorstCase of the stage it runs, with each run at its own bound.
func TestWorstCaseTakesPerRunTimeouts(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "2m", "temporal": "4m", "fault": "3m", "transpile": "1s"}
	f.prop(1)["timeout"], f.prop(2)["timeout"], f.fault()["timeout"] = "10s", "30s", "20s"
	if got := WorstCase(f.load().Models()[0], "deep", []string{"exhaustive"}, 1); got != 122*time.Second {
		t.Fatalf("worst case = %s, want 122s: hold 60s, witness 10s, temporal 30s, fault 20s, two transpiles of 1s", got)
	}
}
