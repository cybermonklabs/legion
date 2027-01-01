package manifest

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fields = map[string]any

const fixtureDir = "tests/models/fixture"
const fixturePatch = fixtureDir + "/faults/guard.patch"
const fixtureMain = fixtureDir + "/fixture.qnt"
const fixtureSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n}\n"

type fixture struct {
	t           *testing.T
	root        string
	model, data fields
	named       []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), model: fields{
		"id": "fixture", "kind": "quint", "dir": fixtureDir, "code": []any{}, "protocol": "This fixture models a lock.", "owner": "DEMO-1",
		"quint":      fields{"main": "fixture.qnt", "module": "fixture", "tests": []any{}},
		"properties": []fields{{"name": "mutex", "kind": "hold"}, {"name": "bothEntered", "kind": "witness"}},
		"faults":     []fields{{"name": "no-guard", "patch": fixturePatch, "violates": "mutex"}}, "inputs": []any{},
		"depths": fields{
			"ci":   fields{"limit": "1m", "simulate": fields{"seed": "0", "samples": 1, "steps": 1}, "exhaustive": fields{"workers": 1, "heap": "1G"}},
			"deep": fields{"simulate": fields{"samples": 1, "steps": 1, "timeout": "1m"}, "exhaustive": fields{"workers": 1, "heap": "1G"}},
		},
	}}
	f.data = fields{"schema": 1, "models": []fields{f.model}}
	f.write(fixtureDir+"/README.md", "")
	f.write(fixtureMain, fixtureSource)
	f.write(fixturePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -1,3 +1,3 @@\n module fixture {\n-  invariant mutex = true\n+  invariant mutex = false\n   val bothEntered = false\n")
	return f
}

func TestALoadOfNamedModelsChecksThoseAlone(t *testing.T) {
	f := newFixture(t)
	broken := maps.Clone(f.model)
	broken["id"] = "broken"
	broken["faults"] = []fields{{"name": "no-guard", "patch": fixtureDir + "/stale.patch", "violates": "mutex"}}
	f.write(fixtureDir+"/stale.patch", "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -1,1 +1,1 @@\n-no such line\n+another\n")
	f.data["models"] = []fields{f.model, broken}
	f.save()
	for name, tc := range map[string]struct {
		named []string
		kept  []string
	}{
		"every model":           {nil, nil},
		"the broken one":        {[]string{"broken"}, nil},
		"both":                  {[]string{"broken", "fixture"}, nil},
		"the sound one":         {[]string{"fixture"}, []string{"fixture"}},
		"one that is not there": {[]string{"absent"}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			catalog, err := Load(t.Context(), f.root, tc.named...)
			if tc.kept == nil {
				if err == nil || !strings.Contains(err.Error(), "patch does not apply") {
					t.Fatalf("got %v, want the refusal of the stale patch", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			kept := []string{}
			for _, m := range catalog.Models() {
				kept = append(kept, m.ID)
			}
			if !slices.Equal(kept, tc.kept) {
				t.Fatalf("the catalog holds %q, want %q", kept, tc.kept)
			}
		})
	}
	f.data["models"] = []fields{f.model, broken, broken}
	f.save()
	if _, err := Load(t.Context(), f.root, "fixture"); err == nil || !strings.Contains(err.Error(), "models[2] (broken).id: duplicate name") {
		t.Fatalf("got %v, want the refusal of an ID that two other models have", err)
	}
}

func TestAnImportFromAnotherModelIsFollowed(t *testing.T) {
	const shared, further = "tests/models/other/shared.qnt", "tests/models/third/further.qnt"
	for name, named := range map[string][]string{"every model": nil, "the named one": {"fixture"}} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.named = named
			f.write(fixtureDir+"/uses.qnt", "module uses {\n  import shared.* from \"../other/shared\"\n}\n")
			f.write(shared, "module shared {}\n")
			f.refused("inputs", "no inputs entry names "+shared)

			f.model["inputs"] = []fields{{"path": shared, "depth": "ci", "use": "quint-test"}}
			f.valid(1)

			f.write(shared, "module shared {\n  import further.* from \"../third/further\"\n}\n")
			f.refused("inputs", "no inputs entry names "+further)

			if err := os.Remove(filepath.Join(f.root, shared)); err != nil {
				t.Fatal(err)
			}
			f.refused("inputs[0].path", "does not exist")
		})
	}
}

func (f *fixture) write(path, data string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) save() {
	f.t.Helper()
	data, err := json.Marshal(f.data)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(Path, string(data))
}

func (f *fixture) load() Manifest {
	f.t.Helper()
	f.save()
	m, err := Load(f.t.Context(), f.root, f.named...)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fixture) valid(count int) {
	f.t.Helper()
	if n := f.load().Len(); n != count {
		f.t.Fatalf("model count = %d, want %d", n, count)
	}
}

func (f *fixture) refused(field, reason string, model ...string) {
	f.t.Helper()
	f.save()
	_, err := Load(f.t.Context(), f.root, f.named...)
	var refusal *Error
	if !errors.As(err, &refusal) {
		f.t.Fatalf("expected a manifest refusal, got %v", err)
	}
	name := "models[0] (fixture)"
	if len(model) > 0 {
		name = model[0]
	}
	prefix := "manifest: " + name + "." + field + ": "
	if !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error(), reason) || strings.Contains(err.Error(), "\n") {
		f.t.Fatalf("got %q, want prefix %q and reason %q", err, prefix, reason)
	}
}

func TestMissingDirectoryNamesDir(t *testing.T) {
	f := newFixture(t)
	f.model["dir"] = "tests/models/missing"
	f.refused("dir", "does not exist")
}

func TestRootDiscoveryFromNestedPackage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		markers map[string]string
		want    bool
	}{
		{"root module", map[string]string{"go.mod": "module example.com/root\ngo 1.23\n", "tools/models/README.md": ""}, true},
		{"legacy workspace", map[string]string{"tools/go.mod": "module example.com/tools\ngo 1.23\n", "go.work": "go 1.23\nuse ./tools\n"}, true},
		{"unrelated module", map[string]string{"go.mod": "module example.com/unrelated\ngo 1.23\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			for name, text := range tc.markers {
				f.write(name, text)
			}
			f.write("packages/example/check/check_test.go", "package check\n")
			got, err := Root(filepath.Join(f.root, "packages/example/check"))
			if !tc.want {
				if err == nil {
					t.Fatalf("unrelated Go module discovered as repository root %q", got)
				}
				return
			}
			if err != nil || got != f.root {
				t.Fatalf("Root = %q, %v; want %q", got, err, f.root)
			}
		})
	}
}

func (f *fixture) add(m fields)             { f.data["models"] = append(f.data["models"].([]fields), m) }
func depth(m fields, name string) fields    { return m["depths"].(fields)[name].(fields) }
func (f *fixture) depth(name string) fields { return depth(f.model, name) }
func (f *fixture) prop(i int) fields        { return f.model["properties"].([]fields)[i] }
func (f *fixture) fault() fields            { return f.model["faults"].([]fields)[0] }

func addProperty(m fields, p fields) { m["properties"] = append(m["properties"].([]fields), p) }
func addComparison(m fields, name, test string) {
	addProperty(m, fields{"name": name, "kind": "hold", "go_test": test})
}

func (f *fixture) addLean() fields {
	f.write(fixtureDir+"/Proofs.lean", "theorem verified : True := by trivial\n")
	lean := fields{"id": "lean", "kind": "lean", "dir": fixtureDir, "code": []any{}, "protocol": "This model proves a trivial theorem.", "owner": "DEMO-1",
		"lean":       fields{"exe": "proof", "proofs": "Proofs.lean", "axioms_script": fixtureMain, "exe_env": "PROOF"},
		"properties": []fields{{"name": "verified", "kind": "hold", "theorem": "Proofs.verified"}}, "faults": []fields{}, "inputs": []fields{},
		"depths": fields{"ci": fields{"limit": "1m"}, "deep": fields{}}}
	f.add(lean)
	return lean
}

func (f *fixture) addGo(m fields, name string) fields {
	f.write(fixtureDir+"/go.mod", "module example.com/fixture\n")
	test := fields{"name": name, "module": fixtureDir, "package": ".", "run": "^TestReplay$"}
	tests, _ := m["go_tests"].([]fields)
	m["go_tests"] = append(tests, test)
	return test
}

func (f *fixture) declareTemporal() {
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  temporal live = always(mutex)\n}\n")
	addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true})
}

func TestSimulateTimeoutMustBeAPositiveDuration(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["simulate"].(fields)["timeout"] = "30m"
	depths := f.load().Models()[0].Depths
	if got := depths["deep"].Simulate.SimulateTimeout; got != 30*time.Minute {
		t.Fatalf("deep simulate timeout = %s, want 30m", got)
	}
	if got := depths["ci"].Simulate.SimulateTimeout; got != 0 {
		t.Fatalf("ci simulate timeout = %s, want none", got)
	}
	for _, value := range []any{"tomorrow", "0s", "-1m", "9223372036854775808ns", 1800, nil} {
		f.depth("deep")["simulate"].(fields)["timeout"] = value
		f.refused("depths.deep.simulate.timeout", "expected a positive Go duration")
	}
}

// A view is a definition of the module TLC checks: the exhaustive stage's own module and main file.
func TestViewMustBeDeclared(t *testing.T) {
	f := newFixture(t)
	bounds := f.depth("ci")["exhaustive"].(fields)
	bounds["view"] = "SymView"
	f.refused("depths.ci.exhaustive.view", "fixture declares no SymView")
	f.write(fixtureDir+"/override.qnt", strings.TrimSuffix(fixtureSource, "}\n")+"  val SymView = 0\n}\n")
	bounds["main"] = "override.qnt"
	f.valid(1)
	if got := f.load().Models()[0].Depths["ci"].Exhaustive.View; got != "SymView" {
		t.Fatalf("view %q, want SymView", got)
	}
	delete(bounds, "main")
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  temporal SymView = always(mutex)\n}\n")
	f.refused("depths.ci.exhaustive.view", "SymView is temporal")
	for _, value := range []any{"", "Sym View", 1, nil} {
		bounds["view"] = value
		f.refused("depths.ci.exhaustive.view", "expected a Quint definition name")
	}
}

// A depth that checks a temporal property in TLC takes no view.
func TestViewRefusedWithTemporal(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  val SymView = 0\n  temporal live = always(mutex)\n}\n")
	addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true, "depths": []string{"ci"}})
	f.depth("deep")["exhaustive"].(fields)["view"] = "SymView"
	f.valid(1)
	f.prop(2)["depths"] = []string{"ci", "deep"}
	f.refused("depths.deep.exhaustive.view", "properties[2] (live) is temporal")
}

func ciPartFixture(t *testing.T) (*fixture, []fields) {
	f := inductiveFixture(t)
	ci := f.depth("ci")
	delete(ci, "exhaustive")
	ci["inductive"].(fields)["faults"] = false
	ci["simulate"].(fields)["samples"] = 10001
	f.model["faults"] = f.model["faults"].([]fields)[1:]
	legs := []fields{
		{"name": "scripted", "part": "scripted"},
		{"name": "samples-one", "part": "witness"},
		{"name": "witness-one", "part": "witness", "members": []string{"bothEntered"}},
		{"name": "samples-two", "part": "witness"},
		{"name": "witness-two", "part": "witness"},
		{"name": "controls", "part": "faults", "members": []string{"proved-fault"}},
		{"name": "proof", "part": "inductive"},
	}
	ci["legs"] = legs
	return f, legs
}

func TestCIPartsRequireEachWitnessAndFaultOnce(t *testing.T) {
	f, legs := ciPartFixture(t)
	ci := f.depth("ci")
	f.valid(1)
	delete(legs[2], "members")
	f.refused("depths.ci.legs", "no witness part requires bothEntered")
	legs[2]["members"] = []string{"bothEntered"}
	legs[4]["members"] = []string{"bothEntered"}
	f.refused("depths.ci.legs[4].members", "bothEntered is already assigned")
	delete(legs[4], "members")
	ci["legs"] = append(slices.Clone(legs[:5]), legs[6])
	f.refused("depths.ci.legs", "no fault part checks proved-fault")
	ci["legs"] = legs
	ci["simulate"].(fields)["seed"] = "18446744073709551615"
	f.refused("depths.ci.legs", "sample shard seed would overflow uint64")
}

func TestFaultPartMayResumeOneCounterexampleSeed(t *testing.T) {
	f, legs := ciPartFixture(t)
	legs[5]["seed"] = "0x8877"
	m := f.load().Models()[0]
	ci := m.Depths["ci"]
	leg, _ := ci.Leg("controls")
	if leg.Seed != "0x8877" || ci.Simulate.Seed != "0" {
		t.Fatalf("fault seed = %q, simulation seed = %q", leg.Seed, ci.Simulate.Seed)
	}
	legs[5]["members"] = []string{"proved-fault", "another"}
	f.refused("depths.ci.legs[5].seed", "requires exactly one fault")
	legs[5]["members"] = []string{"proved-fault"}
	legs[5]["seed"] = "18446744073709551616"
	f.refused("depths.ci.legs[5].seed", "expected an unsigned 64-bit integer string")
	legs[5]["seed"] = "0x88_77"
	f.refused("depths.ci.legs[5].seed", "expected an unsigned 64-bit integer string")
	delete(legs[5], "seed")
	legs[2]["seed"] = "0x8877"
	f.refused("depths.ci.legs[2].seed", "only a fault part can name a reproducer seed")
}

func TestCIPartsDivideInterleavedSamples(t *testing.T) {
	f, parts := ciPartFixture(t)
	legs := f.load().Models()[0].Depths["ci"].Legs
	for i, want := range []struct {
		part           Part
		shard, samples uint64
		seed           string
	}{
		{PartWitness, 0, 2501, "0x0"},
		{PartWitness, 1, 2500, "0x10000000000"},
		{PartWitness, 2, 2500, "0x20000000000"},
		{PartWitness, 3, 2500, "0x30000000000"},
	} {
		got := legs[i+1]
		if got.Part != want.part || got.Shard != want.shard || got.Shards != 4 || got.Samples != want.samples || got.Seed != want.seed {
			t.Errorf("leg %s=%+v, want %+v with four shards", got.Name, got, want)
		}
	}
	f.depth("ci")["simulate"].(fields)["sharded_samples"] = 12000
	ci := f.load().Models()[0].Depths["ci"]
	for i, seed := range []string{"0x0", "0x10000000000", "0x20000000000", "0x30000000000"} {
		if leg := ci.Legs[i+1]; leg.Samples != 3000 || leg.Seed != seed {
			t.Errorf("leg %s=%+v, want 3000 samples from %s", leg.Name, leg, seed)
		}
	}
	if ci.Simulate.Samples != "10001" {
		t.Errorf("sharded_samples changed the depth's samples to %s", ci.Simulate.Samples)
	}
	var total uint64
	for i, expected := range []uint64{4, 3, 3} {
		seed, samples, ok := SampleShard(5, 10, uint64(i), 3)
		if !ok || seed != 5+(uint64(i)<<40) || samples != expected {
			t.Errorf("shard %d: seed %x, samples %d, ok %t", i, seed, samples, ok)
		}
		total += samples
	}
	if total != 10 {
		t.Fatalf("shards covered %d samples, want 10", total)
	}
	f.depth("ci")["simulate"].(fields)["sharded_samples"] = 0
	f.refused("depths.ci.simulate.sharded_samples", "expected a positive integer")
	f.depth("ci")["simulate"].(fields)["sharded_samples"] = 3
	f.refused("depths.ci.legs", "more sample shards than samples")
	f.depth("ci")["simulate"].(fields)["sharded_samples"] = 12000
	f.depth("ci")["legs"] = parts[:1]
	f.refused("depths.ci.simulate.sharded_samples", "no part shards the samples")
}

func TestCIPartsRejectUnsupportedOrIncompletePlans(t *testing.T) {
	field := "depths.ci.legs"
	for _, tc := range []struct {
		name, suffix, reason string
		edit                 func(*fixture, []fields)
	}{
		{"inductive faults", "", "parts require simulation without exhaustive, a fault module, or inductive fault checks", func(f *fixture, _ []fields) {
			f.depth("ci")["inductive"].(fields)["faults"] = true
		}},
		{"Go property", "", "parts do not support Go or temporal properties", func(f *fixture, _ []fields) {
			f.addGo(f.model, "replay")
			addComparison(f.model, "agrees", "replay")
		}},
		{"violate property", "", "parts do not support property mutex", func(f *fixture, _ []fields) {
			f.prop(0)["kind"] = "violate"
		}},
		{"unknown part", "[0].part", "no CI checks for part absent", func(_ *fixture, legs []fields) {
			legs[0]["part"] = "absent"
		}},
		{"scripted twice without members", "[1].part", "scripted parts divide the faults: each must name its members", func(_ *fixture, legs []fields) {
			legs[1]["part"] = "scripted"
		}},
		{"a hold among the scripted faults", "[0].members", "mutex is not a CI scripted check", func(_ *fixture, legs []fields) {
			legs[0]["members"] = []string{"mutex"}
		}},
		{"holds simulated beside the witnesses", "[1].part", "no CI checks for part hold", func(_ *fixture, legs []fields) {
			legs[1]["part"] = "hold"
		}},
		{"missing scripted", "", "no part runs scripted", func(f *fixture, legs []fields) {
			f.depth("ci")["legs"] = legs[1:]
		}},
		{"more shards than samples", "", "more sample shards than samples", func(f *fixture, _ []fields) {
			f.depth("ci")["simulate"].(fields)["samples"] = 1
		}},
		{"simulated hold fault", "", "parts search only faults of inductive holds: proved-fault", func(f *fixture, _ []fields) {
			f.fault()["violates"] = "mutex"
		}},
		{"preservation needs a step", "[6].step", "only a preservation obligation requires a step name", func(_ *fixture, legs []fields) {
			legs[6]["obligation"] = "preserve"
		}},
		{"initial obligation lists a member", "[6]", "the full proof, initiation and false-init control each run once without members", func(_ *fixture, legs []fields) {
			legs[6]["obligation"], legs[6]["members"] = "init", []string{"proved"}
		}},
		{"preservation lists a member", "[6]", "a preservation obligation checks the invariant, not individual holds", func(_ *fixture, legs []fields) {
			legs[6]["obligation"], legs[6]["step"], legs[6]["members"] = "preserve", "branch", []string{"proved"}
		}},
		{"two parts check the same step", "[7].step", "duplicate name", func(f *fixture, legs []fields) {
			legs[6]["obligation"], legs[6]["step"] = "preserve", "branch"
			f.depth("ci")["legs"] = append(slices.Clone(legs), fields{"name": "copy", "part": "inductive", "obligation": "preserve", "step": "branch"})
		}},
		{"unknown obligation", "[6].obligation", "expected init, false-init, preserve or implies", func(_ *fixture, legs []fields) {
			legs[6]["obligation"] = "unknown"
		}},
		{"obligation on a hold shard", "[1]", "only an inductive part can name a proof obligation", func(_ *fixture, legs []fields) {
			legs[1]["obligation"] = "init"
		}},
		{"full and split proof mixed", "", "cannot combine full and separate inductive obligations", func(f *fixture, legs []fields) {
			f.depth("ci")["legs"] = append(slices.Clone(legs), fields{"name": "initial", "part": "inductive", "obligation": "init"})
		}},
		{"incomplete partition", "", "inductive obligations require one initiation, one false-init control and at least one preservation part", func(_ *fixture, legs []fields) {
			legs[6]["obligation"] = "init"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, legs := ciPartFixture(t)
			tc.edit(f, legs)
			f.refused(field+tc.suffix, tc.reason)
		})
	}
}

func TestCIPartsDivideTheScriptedFaults(t *testing.T) {
	f, legs := ciPartFixture(t)
	f.write(fixtureDir+"/fixture_test.qnt", "module fixture_test {\n  run oneTest = true\n  run twoTest = true\n}\n")
	f.model["quint"].(fields)["tests"] = []string{"fixture_test.qnt"}
	for _, name := range []string{"one", "two"} {
		f.model["faults"] = append(f.model["faults"].([]fields), fields{
			"name": name, "patch": f.fault()["patch"], "violates": "mutex", "tests": []string{name + "Test"},
		})
	}
	f.valid(1)
	whole := f.load().Models()[0]
	leg, _ := whole.Depths["ci"].Leg("scripted")
	if !slices.Equal(leg.Stages, []string{"typecheck", "test"}) {
		t.Errorf("whole scripted part stages = %v, want typecheck and test", leg.Stages)
	}
	var names []string
	for _, fault := range leg.Select(whole).Faults {
		names = append(names, fault.Name)
	}
	if !slices.Equal(names, []string{"one", "two"}) {
		t.Errorf("a scripted part without members runs the faults %v, want each", names)
	}

	second := fields{"name": "scripted-two", "part": "scripted", "members": []string{"two"}}
	f.depth("ci")["legs"] = append(slices.Clone(legs), second)
	f.refused("depths.ci.legs[7].part", "scripted parts divide the faults: each must name its members")
	legs[0]["members"] = []string{"one"}
	f.valid(1)
	m := f.load().Models()[0]
	for name, want := range map[string]string{"scripted": "one", "scripted-two": "two"} {
		leg, _ := m.Depths["ci"].Leg(name)
		if !slices.Equal(leg.Stages, []string{"test"}) {
			t.Errorf("part %s stages = %v, want only test", name, leg.Stages)
		}
		if got := leg.Select(m).Faults; len(got) != 1 || got[0].Name != want {
			t.Errorf("part %s runs the faults %v, want %s alone", name, got, want)
		}
	}

	second["members"] = []string{"one"}
	f.refused("depths.ci.legs[7].members", "one is already assigned")
	f.depth("ci")["legs"] = legs
	f.refused("depths.ci.legs", "no scripted part checks two")
}

func TestCIPartsSelectFaultOwnershipWithoutStageList(t *testing.T) {
	f, _ := ciPartFixture(t)
	m := f.load().Models()[0]
	leg, ok := m.Depths["ci"].Leg("controls")
	if !ok {
		t.Fatal("fixture lost its fault part")
	}
	stages, props, err := selected(m, "ci", leg.Name)
	if err != nil || !slices.Equal(stages, []string{"simulate"}) || len(props) != 1 || props[0].Name != "proved" {
		t.Fatalf("fit selection got stages %v and properties %v: %v", stages, props, err)
	}
	leg.Stages = nil
	got := leg.Select(m)
	if len(got.Properties) != 1 || got.Properties[0].Name != "proved" || len(got.Faults) != 1 || got.Faults[0].Name != "proved-fault" {
		t.Fatalf("fault part chose properties %v and faults %v without stage metadata", got.Properties, got.Faults)
	}
}

func TestCIPartsPartitionInductiveHoldsExactlyOnce(t *testing.T) {
	f, legs := ciPartFixture(t)
	f.write(fixtureMain, strings.TrimSuffix(inductiveSource, "}\n")+"  val provedTwo = true\n}\n")
	addProperty(f.model, fields{"name": "provedTwo", "kind": "hold", "stage": "inductive"})
	legs[6]["obligation"], legs[6]["members"] = "implies", []string{"proved"}
	second := fields{"name": "proof-two", "part": "inductive", "obligation": "implies", "members": []string{"provedTwo"}}
	common := append(slices.Clone(legs),
		fields{"name": "initial", "part": "inductive", "obligation": "init"},
		fields{"name": "control", "part": "inductive", "obligation": "false-init"},
		fields{"name": "preservation", "part": "inductive", "obligation": "preserve", "step": "step"},
	)
	f.depth("ci")["legs"] = append(slices.Clone(common), second)
	m := f.load().Models()[0]
	for _, tc := range []struct{ leg, property string }{{"proof", "proved"}, {"proof-two", "provedTwo"}} {
		leg, _ := m.Depths["ci"].Leg(tc.leg)
		got := leg.Select(m)
		if len(got.Properties) != 1 || got.Properties[0].Name != tc.property || len(got.Faults) != 0 {
			t.Errorf("leg %s owns %v and faults %v, want only %s", tc.leg, got.Properties, got.Faults, tc.property)
		}
	}
	second["members"] = []string{"proved"}
	f.refused("depths.ci.legs[10].members", "proved is already assigned")
	second["members"] = []string{"mutex"}
	f.refused("depths.ci.legs[10].members", "mutex is not a CI inductive check")
	f.depth("ci")["legs"] = common
	f.refused("depths.ci.legs", "no inductive part proves provedTwo")
	delete(legs[6], "members")
	f.refused("depths.ci.legs[6].members", "expected an array")
}
