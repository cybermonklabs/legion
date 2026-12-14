package manifest

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidationPathsCoverThePathsValidateChecks(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	lean["dir"] = "packages/example/model"
	lean["code"] = []string{"packages/example/code"}
	lean["lean"].(fields)["axioms_script"] = "packages/example/check-axioms.sh"
	lean["inputs"] = []fields{{"path": "packages/example/input", "depth": "ci", "use": "go-test-data"}}
	test := f.addGo(lean, "replay")
	test["module"] = "packages/example"
	test["package"] = "./go-check"
	addComparison(lean, "goAgrees", "replay")
	patch, target := "packages/example/fault.patch", "packages/example/target"
	f.write(target, "old\n")
	f.write(patch, fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n-old\n+new\n", target, target))
	lean["faults"] = []fields{{"name": "fault", "patch": patch, "violates": "verified"}}
	for _, p := range []string{"packages/example/model/README.md", "packages/example/code", "packages/example/check-axioms.sh", "packages/example/input", "packages/example/go.mod", "packages/example/go-check/keep"} {
		f.write(p, "")
	}
	f.write("packages/example/model/Proofs.lean", "theorem verified : True := by trivial\n")
	f.write(fixtureDir+"/override.qnt", fixtureSource)
	f.depth("deep")["exhaustive"].(fields)["main"] = "override.qnt"
	f.model["quint"].(fields)["tests"] = []string{"fixture.qnt"}
	f.save()
	var checked []string
	m, err := load(t.Context(), f.root, func(path string) {
		if !slices.Contains(checked, path) {
			checked = append(checked, path)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(checked, target) {
		t.Fatalf("validation did not record the fault target %s", target)
	}
	var declared []ReadPath
	for _, item := range m.models {
		paths, err := validationPaths(t.Context(), item.(object), f.root)
		if err != nil {
			t.Fatal(err)
		}
		declared = append(declared, paths...)
	}
	for _, p := range checked {
		if !slices.ContainsFunc(declared, func(d ReadPath) bool {
			return p == d.Path || d.Role != goModuleDirectory &&
				fileKind(filepath.Join(f.root, d.Path), "directory") && Within(d.Path, p)
		}) {
			t.Errorf("undeclared read %s", p)
		}
		// Removing each input must also make validation fail, not merely match a derived glob.
		full := filepath.Join(f.root, p)
		moved := full + ".moved"
		if err := os.Rename(full, moved); err != nil {
			t.Fatal(err)
		}
		_, err := Load(t.Context(), f.root)
		if restore := os.Rename(moved, full); restore != nil {
			t.Fatal(restore)
		}
		if err == nil {
			t.Errorf("validate did not require %s", p)
		}
	}
}

// A fault patch that creates its target names a path the tree does not hold yet:
// the input is the nearest directory above it that exists.
func TestCreatedFaultTargetIsAnInputAtItsNearestExistingDirectory(t *testing.T) {
	f := newFixture(t)
	f.write("packages/example/README.md", "")
	target := "packages/example/new/subdir/file"
	f.write(fixturePatch, fmt.Sprintf("--- /dev/null\n+++ b/%s\n@@ -0,0 +1 @@\n+new\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n-new\n+updated\n", target, target, target))
	paths, err := PatchPaths(filepath.Join(f.root, fixturePatch))
	if err != nil || !paths[target] {
		t.Fatalf("created target: %v, %v", paths, err)
	}
	f.valid(1)
	inputs := validationInputs(t, f.root)
	if !slices.Contains(inputs, "packages/example") || slices.Contains(inputs, target) {
		t.Fatalf("inputs: %v", inputs)
	}
}

func TestFamilyShardTemplateIsNoValidationInput(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	in["path"] = "uncommitted/shard_{shard}.qnt"
	in["generate"] = []string{"generators/fake", "{shard}"}
	f.write("generators/fake", "generator")
	f.model["inputs"] = []fields{in}
	f.valid(1)
	inputs := validationInputs(t, f.root)
	if slices.ContainsFunc(inputs, func(p string) bool { return strings.HasPrefix(p, "uncommitted") }) ||
		!slices.Contains(inputs, "generators/fake") {
		t.Fatalf("inputs: %v", inputs)
	}
}

// Validation reads a Go test module's go.mod through the walk, which reads a
// linked pin at its target, so the target is an input too, and so is each link
// on the way.
func TestLinkedGoModIsReadAtItsTarget(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	test["module"], test["package"] = "packages/example", "."
	addComparison(f.model, "goAgrees", "replay")
	f.write("pins/example.mod", "module example.com/example\ngo 1.23\n")
	f.write("packages/example/example_test.go", "package example\n")
	for link, target := range map[string]string{"packages/example/go.mod": "../../pins/mid.mod", "pins/mid.mod": "example.mod"} {
		if err := os.Symlink(target, filepath.Join(f.root, link)); err != nil {
			t.Fatal(err)
		}
	}
	f.save()
	inputs := validationInputs(t, f.root)
	for _, want := range []string{"packages/example/go.mod", "pins/mid.mod", "pins/example.mod"} {
		if !slices.Contains(inputs, want) {
			t.Errorf("inputs %v lack %s", inputs, want)
		}
	}
}

func validationInputs(t *testing.T, root string) []string {
	t.Helper()
	inputs, err := ValidationInputs(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return inputs
}

// Each model's share of the inputs is its own paths, each with its role, in
// the manifest's order of the models, and ValidationInputs is those shares'
// paths one after another.
func TestValidationInputsByModelGivesEachModelItsOwnInputs(t *testing.T) {
	f := newFixture(t)
	f.addLean()
	f.valid(2)
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	want := []ModelInputs{
		{Model: "fixture", Paths: []ReadPath{{fixtureDir, "model directory"}, {fixtureCode, "modelled code path"}, {fixturePatch, "fault patch"}, {fixtureMain, "fault patch target"}}},
		{Model: "lean", Paths: []ReadPath{{fixtureDir, "model directory"}, {fixtureCode, "modelled code path"}, {fixtureDir + "/Proofs.lean", "Lean proofs file"}, {fixtureMain, "Lean axioms script path"}}},
	}
	if !reflect.DeepEqual(byModel, want) {
		t.Fatalf("inputs by model: %v, want %v", byModel, want)
	}
	var paths []string
	for _, model := range want {
		for _, path := range model.Paths {
			paths = append(paths, path.Path)
		}
	}
	if inputs := validationInputs(t, f.root); !slices.Equal(inputs, paths) {
		t.Fatalf("inputs: %v, want each model's paths in turn", inputs)
	}
}

// A Go comparison's paths carry their roles too: its module's go.mod, its
// package directory, each other module of its workspace, the root go.work's
// members and the module a local replacement names alike, and the path each
// local replacement declares.
func TestValidationInputsByModelGivesAGoComparisonsPathsTheirRoles(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	test["module"], test["package"] = "packages/example", "./check"
	addComparison(f.model, "goAgrees", "replay")
	f.write("packages/example/go.mod", "module example.com/example\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	f.write("packages/example/check/check_test.go", "package check\n")
	f.write("packages/lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("packages/other/go.mod", "module example.com/other\ngo 1.23\n")
	f.write("go.work", "go 1.23\n\nuse (\n\t./packages/example\n\t./packages/other\n)\n")
	f.save()
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	want := []ModelInputs{{Model: "fixture", Paths: []ReadPath{
		{fixtureDir, "model directory"}, {fixtureCode, "modelled code path"}, {fixturePatch, "fault patch"}, {fixtureMain, "fault patch target"},
		{"packages/example/go.mod", "Go module file"}, {"packages/example/check", "Go package directory"},
		{"packages/lib", "Go workspace module"}, {"packages/other", "Go workspace module"}, {"packages/lib", "Go replacement path"},
	}}}
	if !reflect.DeepEqual(byModel, want) {
		t.Fatalf("inputs by model: %v, want %v", byModel, want)
	}
}

// A model that names one code path and no fault, input or Go test reads that
// path and its directory, so no model's share is empty.
func TestAModelThatNamesNothingElseReadsItsDirectory(t *testing.T) {
	f := newFixture(t)
	f.model["faults"] = []fields{}
	f.valid(1)
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []ModelInputs{{Model: "fixture", Paths: []ReadPath{{fixtureDir, "model directory"}, {fixtureCode, "modelled code path"}}}}; !reflect.DeepEqual(byModel, want) {
		t.Fatalf("inputs by model: %v, want %v", byModel, want)
	}
}

// A manifest of no model has no share and no input.
func TestAManifestOfNoModelHasNoInputs(t *testing.T) {
	f := newFixture(t)
	f.data["models"] = []fields{}
	f.valid(0)
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil || len(byModel) != 0 {
		t.Fatalf("inputs by model: %v, %v; want none", byModel, err)
	}
	if inputs := validationInputs(t, f.root); inputs != nil {
		t.Fatalf("inputs: %v, want none", inputs)
	}
}

// tlcRunCount groups the runs of tlcRuns by kind, which only this test needs.
func tlcRunCount(config, depth object, props []property, faults []fault, stages []string) map[string]int {
	counts := make(map[string]int, len(tlcKinds))
	for _, k := range tlcKinds {
		counts[k] = 0
	}
	for _, run := range tlcRuns(config, depth, props, faults, stages) {
		counts[run.kind]++
	}
	return counts
}

func TestRunCountAndBudgetDependOnStagesAndEntry(t *testing.T) {
	o := func(items fields) object {
		t.Helper()
		result := newObject()
		for key, value := range items {
			result.put(key, value)
		}
		return result
	}
	config := o(fields{"main": "model.qnt", "module": "example"})
	props := []property{{name: "first", kind: "hold"}, {name: "second", kind: "hold"}, {name: "broken", kind: "violate"}, {name: "always", kind: "hold", temporal: true},
		{name: "never", kind: "violate", temporal: true}, {name: "reached", kind: "witness"}, {name: "goOnly", kind: "hold", goTest: true}}
	faults := []fault{{violates: "always"}, {violates: "always"}, {violates: "first"}, {violates: "reached"}, {violates: "goOnly"}}
	// A transpile of the entry, and one for each fault's patched tree, at the transpile bound.
	bounds := o(fields{"timeout": "11s", "timeouts": o(fields{"hold": "2s", "temporal": "5s", "witness": "7s", "fault": "3s", "transpile": "4s"})})
	depth := o(fields{"exhaustive": bounds, "simulate": o(fields{"main": "./model.qnt"})})
	backed := map[string]int{"hold": 1, "violate": 0, "temporal": 2, "witness": 0, "fault": 3, "transpile": 4}
	unbacked := map[string]int{"hold": 1, "violate": 1, "temporal": 2, "witness": 1, "fault": 4, "transpile": 5}
	empty := map[string]int{"hold": 0, "violate": 0, "temporal": 0, "witness": 0, "fault": 0, "transpile": 0}
	check := func(d object, stages []string, want map[string]int, seconds int64) {
		t.Helper()
		if got := tlcRunCount(config, d, props, faults, stages); !maps.Equal(got, want) {
			t.Errorf("counts=%v, want %v", got, want)
		}
		if got := tlcBudget(config, d, props, faults, stages); got.Int64() != seconds*int64(time.Second) {
			t.Errorf("budget=%s, want %ds", got, seconds)
		}
	}
	check(depth, searchStages, backed, 21+4*4)
	check(depth, []string{"exhaustive"}, unbacked, 42+5*4)
	for _, override := range []object{o(fields{"main": "other.qnt"}), o(fields{"module": "other"})} {
		check(o(fields{"exhaustive": bounds, "simulate": override}), searchStages, unbacked, 42+5*4)
	}
	check(depth, []string{"simulate"}, empty, 0)
	check(o(fields{"simulate": newObject()}), searchStages, empty, 0)
}
