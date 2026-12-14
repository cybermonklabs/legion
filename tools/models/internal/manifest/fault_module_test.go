package manifest

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const faultModuleSource = "module faults_ci {\n  val caught_no_guard = true\n}\n"

// addFaultModule gives the fixture's ci depth a fault module in place of its exhaustive bounds.
func (f *fixture) addFaultModule(source string) fields {
	f.t.Helper()
	f.write(f.model["dir"].(string)+"/faults_ci.qnt", source)
	delete(f.depth("ci"), "exhaustive")
	module := fields{"main": "faults_ci.qnt", "module": "faults_ci"}
	f.depth("ci")["faults"] = module
	return module
}

func TestFaultModuleGivesTheRunnerItsEffectiveBounds(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)["samples"] = 10000
	depths := f.load().Models()[0].Depths
	want := &FaultModule{Main: "faults_ci.qnt", Module: "faults_ci", Samples: "10000", Steps: "1"}
	if !reflect.DeepEqual(depths["ci"].Faults, want) || depths["deep"].Faults != nil {
		t.Fatalf("ci faults = %+v, deep faults = %+v, want %+v at ci only", depths["ci"].Faults, depths["deep"].Faults, want)
	}
}

func TestFaultModuleRefusesALeanModel(t *testing.T) {
	f := newFixture(t)
	depth(f.addLean(), "ci")["faults"] = fields{"main": "Proofs.lean", "module": "Proofs"}
	f.refused("depths.ci.faults", "only a Quint model runs a fault module", "models[1] (lean)")
}

func TestFaultModuleRefusesADepthWithExhaustive(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureDir+"/faults_ci.qnt", faultModuleSource)
	f.depth("ci")["faults"] = fields{"main": "faults_ci.qnt", "module": "faults_ci"}
	f.refused("depths.ci.faults", "a depth with exhaustive runs each fault as a patch, so it takes no fault module")
}

// Without exhaustive, deep would pass the other refusals, and then no scheduled depth would run a fault's patch.
func TestFaultModuleRefusesTheDeepDepth(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	delete(f.depth("deep"), "exhaustive")
	f.depth("deep")["faults"] = fields{"main": "faults_ci.qnt", "module": "faults_ci"}
	f.refused("depths.deep.faults", "each fault keeps its patch, which runs at deep, so deep takes no fault module")
}

// deep leaves out a property it does not check, and with it the property's faults, so a fault the ci
// module decides would have its patch run at no scheduled depth.
func TestFaultModuleRefusesAFaultWhosePropertyDeepDoesNotCheck(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	f.prop(0)["depths"] = []string{"ci"}
	f.refused("faults[0]", "depths.ci.faults would decide fault no-guard, so its patch would run at no scheduled depth, since deep does not check its property mutex")
}

func TestFaultModuleRefusesADepthWithoutSimulate(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	delete(f.depth("ci"), "simulate")
	f.refused("depths.ci.faults", "this depth has no simulate")
}

func TestFaultModuleMainMustBeARegularFileInTheModelDirectory(t *testing.T) {
	for _, row := range []struct{ main, reason string }{
		{"missing.qnt", "file does not exist: missing.qnt"},
		{"faults", "file does not exist: faults"}, // The directory that holds the fixture's patch.
		{"../fixture/faults_ci.qnt", "expected a relative path without .."},
		{"", "expected a relative path without .."},
	} {
		t.Run(row.main, func(t *testing.T) {
			f := newFixture(t)
			f.addFaultModule(faultModuleSource)["main"] = row.main
			f.refused("depths.ci.faults.main", row.reason)
		})
	}
}

func TestFaultModuleMustBeDeclaredInItsFile(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)["module"] = "other"
	f.refused("depths.ci.faults.module", "other is not declared in faults_ci.qnt")
}

func TestFaultModuleMustDeclareAWitnessForEachFault(t *testing.T) {
	for _, row := range []struct{ name, source, reason string }{
		{"missing", faultModuleSource, "faults_ci declares no witness caught_both_entered"},
		{"temporal", strings.TrimSuffix(faultModuleSource, "}\n") + "  temporal caught_both_entered = always(true)\n}\n",
			"caught_both_entered is temporal, but a witness is a state observation"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFixture(t)
			f.addFaultModule(row.source)
			f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "both-entered", "patch": fixturePatch, "violates": "mutex"})
			f.refused("depths.ci.faults.module", row.reason)
		})
	}
}

func TestFaultModuleNeedsNoWitnessForAFaultItDoesNotDecide(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	addProperty(f.model, fields{"name": "deepOnly", "kind": "hold", "depths": []string{"deep"}})
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  invariant deepOnly = true\n}\n")
	f.model["faults"] = append(f.model["faults"].([]fields),
		fields{"name": "go-mutant", "patch": fixturePatch, "violates": "agrees"},     // A Go fault keeps its patch in go-tests.
		fields{"name": "deep-mutant", "patch": fixturePatch, "violates": "deepOnly"}) // ci does not check deepOnly.
	f.valid(1)
}

func TestFaultModuleRefusesTwoFaultsThatShareAWitness(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	// The fixture's fault no-guard and this one both name the witness caught_no_guard.
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "no_guard", "patch": fixturePatch, "violates": "mutex"})
	f.refused("depths.ci.faults", "faults no-guard and no_guard share the witness caught_no_guard")
}

func TestFaultModuleRefusesAnEntryWithNoFaults(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)
	f.model["faults"] = []fields{}
	f.refused("depths.ci.faults", "no planted fault that the simulate stage runs at this depth")
}

func TestFaultModuleBoundsArePositiveIntegers(t *testing.T) {
	f := newFixture(t)
	module := f.addFaultModule(faultModuleSource)
	for _, key := range []string{"samples", "steps"} {
		for _, value := range []any{0, -1, 1.5, "10", nil} {
			module[key] = value
			f.refused("depths.ci.faults."+key, "expected a positive integer")
		}
		module[key] = 10
	}
	f.valid(1)
	module["seed"] = "0x6542"
	f.refused("depths.ci.faults.seed", "unknown field")
}

func TestListingsShowTheFaultModule(t *testing.T) {
	f := newFixture(t)
	f.addFaultModule(faultModuleSource)["steps"] = 30
	m := f.load()
	text := depth(textSettings(t, m), "ci")["faults"]
	if want := map[string]any{"main": "faults_ci.qnt", "module": "faults_ci", "steps": float64(30), "samples": float64(1)}; !reflect.DeepEqual(text, want) {
		t.Errorf("list faults = %v, want %v with the simulate samples", text, want)
	}
	var out bytes.Buffer
	if err := m.List(&out, true); err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Models []struct {
			Depths map[string]map[string]any
		}
	}
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	raw := listed.Models[0].Depths["ci"]["faults"]
	if want := map[string]any{"main": "faults_ci.qnt", "module": "faults_ci", "steps": float64(30)}; !reflect.DeepEqual(raw, want) {
		t.Errorf("list --json faults = %v, want %v without defaults", raw, want)
	}
}

func TestValidationInputsCoverTheFaultModule(t *testing.T) {
	f := newFixture(t)
	dir := "packages/example/model"
	f.model["dir"] = dir
	f.write(dir+"/README.md", "")
	f.write(dir+"/fixture.qnt", fixtureSource)
	f.write("packages/example/lock.go", "")
	f.model["code"] = []any{"packages/example/lock.go"}
	f.addFaultModule(faultModuleSource)
	f.save()
	var checked []string
	if _, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) }); err != nil {
		t.Fatal(err)
	}
	module := dir + "/faults_ci.qnt"
	if !slices.Contains(checked, module) {
		t.Fatalf("validation did not read %s: %v", module, checked)
	}
	if inputs := validationInputs(t, f.root); !slices.Contains(inputs, dir) {
		t.Fatalf("no input covers %s: %v", module, inputs)
	}
}
