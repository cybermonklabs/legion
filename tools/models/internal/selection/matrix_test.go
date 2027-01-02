package selection

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func catalogModel(t *testing.T, id string) manifest.Model {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Models []json.RawMessage }
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, raw := range catalog.Models {
		m, err := manifest.ModelOf(raw)
		if err != nil {
			t.Fatal(err)
		}
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("the manifest has no %s entry", id)
	return manifest.Model{}
}

func deepLists(t *testing.T, root string, models []manifest.Model, o Options, r *manifest.Runner) []ListLeg {
	t.Helper()
	o.Depth = "deep"
	got, err := Lists(t.Context(), root, models, o, r, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Each deep leg runs at the --jobs the fit rule gives that leg on HostedRunner, the figure models
// validate checked. The runner the leg lands on runs it at that --jobs wherever the fit rule holds
// there, even a runner smaller than HostedRunner. Where the runner has fewer CPUs than that --jobs,
// or the fit rule breaks on it at that --jobs, the leg fails, naming both runners: it never takes a
// smaller --jobs, so the run that finds the mismatch is the notice to correct HostedRunner.
func TestSelectFitsDeepLegs(t *testing.T) {
	m := catalogModel(t, "agentsession")
	legs := m.Depths["deep"].Legs
	if len(legs) < 2 {
		t.Fatalf("agentsession has %d deep legs, want the legs that the hosted runner runs", len(legs))
	}
	var want []ListLeg
	for _, leg := range legs {
		hosted := manifest.Fit(m, "deep", leg.Name, manifest.HostedRunner)
		if !hosted.Fits || hosted.Jobs != 4 {
			t.Fatalf("leg %s: Fit on HostedRunner = %+v, want --jobs 4", leg.Name, hosted)
		}
		var checks []DeepCheck
		for _, p := range m.Properties {
			if p.ChecksAt("deep") && slices.Contains(leg.Properties, p.Name) {
				checks = append(checks, DeepCheck{Name: p.Name, Check: DeepCheckID(m.ID, p.Name)})
			}
		}
		want = append(want, ListLeg{ID: m.ID + "/" + leg.Name, Model: m.ID, Leg: leg.Name, Route: RouteRunner, Jobs: 4, Java: true, Properties: checks,
			Reason: fmt.Sprintf("the fit rule's worst case at --jobs 4 is %g minutes and %g GiB of heaps", hosted.WorstMinutes, hosted.HeapGiB)})
	}
	r := manifest.HostedRunner
	if got := deepLists(t, t.TempDir(), []manifest.Model{m}, Options{}, &r); !reflect.DeepEqual(got, want) {
		t.Fatalf("on HostedRunner: %+v, want %+v", got, want)
	}
	for _, tc := range []struct {
		name  string
		r     manifest.Runner
		names []string
	}{
		{"12 GiB", manifest.Runner{CPUs: 4, MemoryGiB: 12, LimitMinutes: 360}, []string{"11.5", "12 GiB", "HostedRunner", "15 GiB", "--jobs 4"}},
		{"3 CPUs", manifest.Runner{CPUs: 3, MemoryGiB: 15, LimitMinutes: 360}, []string{"3 CPUs", "HostedRunner", "4 CPUs", "--jobs 4"}},
		{"2 GiB", manifest.Runner{CPUs: 4, MemoryGiB: 2, LimitMinutes: 360}, []string{"2 GiB", "HostedRunner", "15 GiB", "--jobs 4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := deepLists(t, t.TempDir(), []manifest.Model{m}, Options{}, &tc.r)
			if len(got) != len(legs) {
				t.Fatalf("got %+v, want one unfit row for each of the %d legs", got, len(legs))
			}
			for _, leg := range got {
				if leg.Route != RouteUnfit || leg.Jobs != 4 {
					t.Errorf("leg %s: %+v, want unfit at --jobs 4", leg.ID, leg)
				}
				for _, name := range tc.names {
					if !strings.Contains(leg.Reason, name) {
						t.Errorf("leg %s: reason %q does not name %q", leg.ID, leg.Reason, name)
					}
				}
			}
		})
	}
	smaller := manifest.Runner{CPUs: 4, MemoryGiB: 13, LimitMinutes: 360}
	got := deepLists(t, t.TempDir(), []manifest.Model{m}, Options{}, &smaller)
	if len(got) != len(legs) {
		t.Fatalf("on 13 GiB: %+v, want one row for each of the %d legs", got, len(legs))
	}
	for i, leg := range got {
		if leg.Route != RouteRunner || leg.Jobs != 4 || leg.Reason != want[i].Reason {
			t.Errorf("on 13 GiB, leg %s: %+v, want it run at --jobs 4: %s", leg.ID, leg, want[i].Reason)
		}
	}
}

// A selection with no deep leg still gives the matrix one row, since GitHub fails a matrix with
// none; it stands for every check of every model at deep, so each reads as not run.
func TestSelectNeverEmpty(t *testing.T) {
	quick := legged()
	quick.ID = "quick"
	quick.Properties = []manifest.Property{{Name: "fastOnly", Kind: "hold", Depths: []string{"ci"}}}
	models := []manifest.Model{legged(), quick}
	none := ListLeg{ID: "none", Route: RouteNone, Reason: "no leg selected", Properties: []DeepCheck{
		{Name: "safe", Check: "notice-deep-safe"}, {Name: "live", Check: "notice-deep-live"}, {Name: "agrees", Check: "notice-deep-agrees"}}}
	for _, o := range []Options{{Models: []string{"quick"}}, {Properties: []string{"fastOnly"}}} {
		if got := deepLists(t, t.TempDir(), models, o, nil); !reflect.DeepEqual(got, []ListLeg{none}) {
			t.Errorf("%+v: got %+v, want %+v", o, got, []ListLeg{none})
		}
	}
	got, err := json.Marshal(deepLists(t, t.TempDir(), nil, Options{}, nil))
	if err != nil || string(got) != `[{"id":"none","model":"","leg":"","route":"none","jobs":0,"java":false,"lean":false,"properties":[],"reason":"no leg selected"}]` {
		t.Fatalf("empty catalog: %s %v", got, err)
	}
}

// A leg that needs PostgreSQL or Bun names the dependency that the hosted runner lacks.
func TestSelectRoutesPostgresAndBunLegsToAJob(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".bun-version"), []byte("1.3.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lean := manifest.Model{ID: "proof", Kind: "lean", Properties: []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "replay"}},
		GoTests: []manifest.GoTest{{Name: "replay", Postgres: true}}, Depths: map[string]manifest.Depth{"deep": {}}}
	family := manifest.Model{ID: "family", Kind: "quint", Properties: []manifest.Property{{Name: "safe", Kind: "hold"}},
		Inputs: []manifest.Input{{Family: "approved", Depth: "deep", Generate: []string{"bun", "shard_{shard}.ts"}}},
		Depths: map[string]manifest.Depth{"deep": {Exhaustive: &manifest.Search{}}}}
	got := deepLists(t, root, []manifest.Model{legged(), lean, family}, Options{}, nil)
	if len(got) != 3 || slices.ContainsFunc(got, func(l ListLeg) bool { return l.Route != RouteJob || l.Jobs != 0 }) {
		t.Fatalf("got %+v, want three job legs", got)
	}
	for i, need := range []string{"PostgreSQL", "PostgreSQL", "Bun"} {
		want := "needs " + need + ", which the hosted runner profile does not supply; use a Bazel target that declares those dependencies"
		if reason := got[i].Reason; reason != want {
			t.Errorf("%s: reason %q, want %q", got[i].ID, reason, want)
		}
	}
}

// Spec ids refuse a word of digits, or of one letter and digits, as a position, so such a word of
// a property's name gives each digit by its name.
func TestDeepCheckIDIsTheKebabCaseOfTheProperty(t *testing.T) {
	for property, want := range map[string]string{
		"NoSecondStart":             "agentsession-deep-no-second-start",
		"duplicateAcknowledged":     "agentsession-deep-duplicate-acknowledged",
		"swapHeader_of_not_allowed": "agentsession-deep-swap-header-of-not-allowed",
		"T1":                        "agentsession-deep-t-one",
		"T1_structure":              "agentsession-deep-t-one-structure",
		"HTTPRequest2":              "agentsession-deep-http-request2",
		"step_12":                   "agentsession-deep-step-one-two",
	} {
		if got := DeepCheckID("agentsession", property); got != want {
			t.Errorf("DeepCheckID(%q) = %q, want %q", property, got, want)
		}
	}
	if got := DeepCheckID("lock-v2", "mutex"); got != "lock-v-two-deep-mutex" {
		t.Errorf("a model id with a position word: %q", got)
	}
}

// The inductive stage runs Apalache on a Java runtime, so a leg that runs it needs Java even where
// its depth has no exhaustive stage.
func TestSelectJavaForInductive(t *testing.T) {
	models := catalog()[:1]
	models[0].Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "proved", Kind: "hold", Stage: "inductive"}}
	models[0].Depths = map[string]manifest.Depth{"ci": {Simulate: &manifest.Search{}, Inductive: &manifest.Inductive{Invariant: "strong"}}}
	for _, row := range []struct {
		stages []string
		java   bool
	}{{nil, true}, {[]string{"inductive"}, true}, {[]string{"simulate"}, false}} {
		got, err := Matrix(t.Context(), t.TempDir(), models, Options{Depth: "ci", Stages: row.stages}, nil, io.Discard)
		if want := []Leg{{ID: "fixture", Model: "fixture", Kind: "quint", Java: row.java}}; err != nil || !slices.Equal(got, want) {
			t.Errorf("--stage %v: got %v (%v), want %v", row.stages, got, err, want)
		}
	}
}

func TestDeepPartitionsCoverEachPropertyAndItsFaults(t *testing.T) {
	for _, tc := range []struct{ model, property, leg string }{
		{"agentsession", "duplicateAcknowledged", "witnesses"},
		{"stall-notice-envoy", "toldCurrent", "confirmation"},
		{"order-replay-fixture", "tracesDecode", "ordering-and-replay"},
		{"order-gaps-fixture", "storeLossGapSeen", "ordering-and-gaps"},
	} {
		t.Run(tc.model, func(t *testing.T) { assertDeepPartition(t, tc.model, tc.property, tc.leg) })
	}
}

func assertDeepPartition(t *testing.T, id, property, wantLeg string) {
	t.Helper()
	var m manifest.Model
	if strings.HasSuffix(id, "-fixture") {
		data, err := os.ReadFile(filepath.Join("testdata", id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		m, err = manifest.ModelOf(data)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		m = catalogModel(t, id)
	}
	root := t.TempDir()
	models := []manifest.Model{m}
	legs := deepLists(t, root, models, Options{}, nil)
	if len(legs) != 2 {
		t.Fatalf("got %d legs, want two", len(legs))
	}
	seen := make(map[string]int, len(m.Properties))
	decider := make(map[string]string, len(m.Properties))
	runs := make(map[string][]string, len(m.Faults))
	for _, leg := range legs {
		if leg.Route != RouteRunner || leg.Jobs < 1 {
			t.Fatalf("leg %s cannot run: %s", leg.ID, leg.Reason)
		}
		selected, err := Select(t.Context(), root, models, Options{Models: []string{m.ID}, Depth: "deep", Leg: leg.Leg, Jobs: leg.Jobs}, nil, io.Discard)
		if err != nil || len(selected) != 1 {
			t.Fatalf("selecting %s: %v, %v", leg.ID, selected, err)
		}
		if got := DeepChecks([]manifest.Model{selected[0].Model}); !slices.Equal(got, leg.Properties) {
			t.Fatalf("run and list disagree for %s: %v vs %v", leg.ID, got, leg.Properties)
		}
		for _, check := range leg.Properties {
			seen[check.Name]++
			decider[check.Name] = leg.Leg
		}
		for _, f := range selected[0].Faults {
			runs[f.Name] = append(runs[f.Name], leg.Leg)
		}
	}
	deep := make(map[string]bool, len(m.Properties))
	for _, p := range m.Properties {
		want := 0
		if deep[p.Name] = p.ChecksAt("deep"); deep[p.Name] {
			want = 1
		}
		if seen[p.Name] != want {
			t.Errorf("%s selected %d times, want %d", p.Name, seen[p.Name], want)
		}
	}
	for _, f := range m.Faults {
		if !deep[f.Violates] {
			if len(runs[f.Name]) != 0 {
				t.Errorf("%s runs in legs %q, though deep does not check %s", f.Name, runs[f.Name], f.Violates)
			}
			continue
		}
		if seen[f.Violates] != 1 {
			t.Errorf("%s has no uniquely selected baseline for %s", f.Name, f.Violates)
		}
		if want := []string{decider[f.Violates]}; !slices.Equal(runs[f.Name], want) {
			t.Errorf("%s runs in legs %q, want only %q, the leg that decides %s", f.Name, runs[f.Name], want, f.Violates)
		}
	}
	filtered := deepLists(t, root, models, Options{Properties: []string{property}}, nil)
	if len(filtered) != 1 || filtered[0].Leg != wantLeg || len(filtered[0].Properties) != 1 || filtered[0].Properties[0].Name != property {
		t.Fatalf("%s route: %+v", property, filtered)
	}
}
