package manifest

import (
	"os"
	"path/filepath"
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

func TestRootModuleGoTestKeepsWorkingDirectoryAndTracksOwner(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	test["module"], test["package"] = "packages/example", "./check"
	addComparison(f.model, "goAgrees", "replay")
	f.write("go.mod", "module example.com/root\ngo 1.23\n")
	f.write("packages/example/check/check_test.go", "package check\nimport \"testing\"\nfunc TestReplay(t *testing.T) {}\n")
	f.save()
	var checked []string
	catalog, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) })
	if err != nil {
		t.Fatal(err)
	}
	got := catalog.Models()[0].GoTests[0]
	if got.Module != "packages/example" || got.Package != "./check" {
		t.Fatalf("Go test working directory changed: %+v", got)
	}
	if !slices.Contains(checked, "go.mod") {
		t.Fatalf("validation did not read the owning root module: %v", checked)
	}
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel) != 1 || !slices.Contains(byModel[0].Paths, ReadPath{"go.mod", "Go module file"}) ||
		!slices.Contains(byModel[0].Paths, ReadPath{"packages/example/check", "Go package directory"}) {
		t.Fatalf("validation inputs omit the module owner or declared package: %v", byModel)
	}
	test["package"] = "./missing"
	f.refused("go_tests[0].package", "directory does not exist")
}

func TestGoTestModuleFileLinkedOutsideTheRepositoryIsRefused(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.com/example\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, target string
		refused      bool
	}{
		{"outside", filepath.Join(outside, "go.mod"), true},
		{"control: inside", "../shared.mod", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			test := f.addGo(f.model, "replay")
			test["module"], test["package"] = "packages/example", "./check"
			addComparison(f.model, "goAgrees", "replay")
			f.write("packages/example/check/check_test.go", "package check\n")
			f.write("packages/shared.mod", "module example.com/example\ngo 1.23\n")
			if err := os.Symlink(tc.target, filepath.Join(f.root, "packages/example/go.mod")); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				f.refused("go_tests[0].module", "outside the repository")
			} else {
				f.valid(1)
			}
		})
	}
}

func TestRootReplacementOfANestedModuleReadsTheRootPinsNotTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name, replace, alias string
	}{
		{"parent path", "../..", ""},
		{"link to the root", "../../alias", "alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			test := f.addGo(f.model, "replay")
			test["module"], test["package"] = "packages/nested", "./check"
			addComparison(f.model, "goAgrees", "replay")
			f.write("go.mod", "module example.com/root\ngo 1.23\n")
			if tc.alias != "" {
				if err := os.Symlink(".", filepath.Join(f.root, tc.alias)); err != nil {
					t.Fatal(err)
				}
			}
			f.write("packages/nested/go.mod", "module example.com/nested\ngo 1.23\nrequire example.com/root v0.0.0\nreplace example.com/root => "+tc.replace+"\n")
			f.write("packages/nested/check/check_test.go", "package check\n")
			f.save()
			byModel, err := ValidationInputsByModel(t.Context(), f.root)
			if err != nil {
				t.Fatal(err)
			}
			want := []ModelInputs{{Model: "fixture", Paths: []ReadPath{
				{fixtureDir, "model directory"}, {fixturePatch, "fault patch"}, {fixtureMain, "fault patch target"},
				{"packages/nested/go.mod", "Go module file"}, {"packages/nested/check", "Go package directory"},
				{"go.mod", "Go module file"}, {"go.sum", "Go module file"},
			}}}
			if !reflect.DeepEqual(byModel, want) {
				t.Fatalf("inputs by model: %v, want %v", byModel, want)
			}
		})
	}
}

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
