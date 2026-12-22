package manifest

import (
	"reflect"
	"slices"
	"testing"
)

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
		{Model: "fixture", Paths: []ReadPath{{fixtureDir, "model directory"}, {fixturePatch, "fault patch"}, {fixtureMain, "fault patch target"}}},
		{Model: "lean", Paths: []ReadPath{{fixtureDir, "model directory"}, {fixtureDir + "/Proofs.lean", "Lean proofs file"}, {fixtureMain, "Lean axioms script path"}}},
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
		{fixtureDir, "model directory"}, {fixturePatch, "fault patch"}, {fixtureMain, "fault patch target"},
		{"packages/example/go.mod", "Go module file"}, {"packages/example/check", "Go package directory"},
		{"packages/lib", "Go workspace module"}, {"packages/other", "Go workspace module"}, {"packages/lib", "Go replacement path"},
	}}}
	if !reflect.DeepEqual(byModel, want) {
		t.Fatalf("inputs by model: %v, want %v", byModel, want)
	}
}

// A model that names no code, fault, input or Go test still reads its
// directory, so no model's share is empty.
func TestAModelThatNamesNothingElseReadsItsDirectory(t *testing.T) {
	f := newFixture(t)
	f.model["faults"] = []fields{}
	f.valid(1)
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []ModelInputs{{Model: "fixture", Paths: []ReadPath{{fixtureDir, "model directory"}}}}; !reflect.DeepEqual(byModel, want) {
		t.Fatalf("inputs by model: %v, want %v", byModel, want)
	}
}
