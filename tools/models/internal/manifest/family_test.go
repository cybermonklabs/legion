package manifest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func familyInput() fields {
	return fields{"family": "approved", "path": "shards/approved_{shard}.qnt", "shards": 16, "depth": "deep", "use": "tlc-main", "timeout": "75m"}
}

func TestFamilyAcceptsMissingShardAndOnlyChecksGeneratorProgram(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	f.model["inputs"] = []fields{in}
	f.valid(1)
	f.write("generators/fake", "fake generator")
	f.write(".bun-version", "1.4.4\n")
	f.write("tools/go.mod", "module example.com/tools\n\ngo 1.27.3\n")
	f.write("quint-row.txt", "quint 0.35.0 "+strings.Repeat("a", 64)+"\n")
	t.Setenv("QUINT_ROW", filepath.Join(f.root, "quint-row.txt"))
	for _, p := range []string{"generators/fake", "bun", "go", "quint"} {
		in["generate"] = []string{p, "script-does-not-exist", "{shard}"}
		m := f.load().Models()[0].Inputs[0]
		if m.Shards != 16 || m.Family != "approved" || m.Generate[0] != p {
			t.Fatal(m)
		}
	}
}

func goGeneratorFixture(t *testing.T, generate ...string) (*fixture, fields) {
	f := newFixture(t)
	in := familyInput()
	in["generate"] = generate
	f.model["inputs"] = []fields{in}
	f.write("go.mod", "module example.com/root\ngo 1.23\n")
	f.write("tools/models/README.md", "")
	f.write("generators/shards/main.go", "package main\n")
	return f, in
}

func TestGoGeneratorUsesRootModulePin(t *testing.T) {
	f, _ := goGeneratorFixture(t, "go", "run", "generators/shards/main.go", "{shard}")
	f.save()
	var checked []string
	catalog, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) })
	if err != nil {
		t.Fatal(err)
	}
	if got := catalog.Models()[0].Inputs[0].Generate; !slices.Equal(got, []string{"go", "run", "generators/shards/main.go", "{shard}"}) {
		t.Fatalf("generator = %v", got)
	}
	if !slices.Contains(checked, "go.mod") {
		t.Fatalf("generator validation did not read its root Go pin: %v", checked)
	}
	byModel, err := ValidationInputsByModel(t.Context(), f.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel) != 1 || !slices.Contains(byModel[0].Paths, ReadPath{"go.mod", "generator tool pin"}) ||
		!slices.Contains(byModel[0].Paths, ReadPath{"generators/shards/main.go", "generator Go file"}) {
		t.Fatalf("generator validation inputs omit the root Go pin or the generator's Go file: %v", byModel)
	}
	f.write("go.mod", "module example.com/root\n")
	f.refused("inputs[0].generate[0]", "pinned tool")
}

func TestGoGeneratorTemplateFilesAreCheckedAndReadForEachShard(t *testing.T) {
	for _, tc := range []struct {
		name     string
		generate []string
		field    string
	}{
		{"template operand", []string{"go", "run", "generators/gen_{shard}.go"}, "inputs[0].generate[2]"},
		{"template operand under -C", []string{"go", "-C", "generators", "run", "gen_{shard}.go"}, "inputs[0].generate[4]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, in := goGeneratorFixture(t, tc.generate...)
			in["shards"] = 3
			shards := []string{"generators/gen_0.go", "generators/gen_1.go", "generators/gen_2.go"}
			for _, name := range shards {
				f.write(name, "package main\n")
			}
			f.save()
			var checked []string
			if _, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) }); err != nil {
				t.Fatal(err)
			}
			byModel, err := ValidationInputsByModel(t.Context(), f.root)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range shards {
				if !slices.Contains(checked, name) {
					t.Errorf("validation did not read %s: %v", name, checked)
				}
				if len(byModel) != 1 || !slices.Contains(byModel[0].Paths, ReadPath{name, "generator Go file"}) {
					t.Errorf("validation inputs omit %s: %v", name, byModel)
				}
			}
			if err := os.Remove(filepath.Join(f.root, shards[2])); err != nil {
				t.Fatal(err)
			}
			f.refused(tc.field, "go run cannot build this package")
		})
	}
}

func TestMissingGoGeneratorPinDoesNotReadToolsGoMod(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.com/tools\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
	}{
		{"no module", func(*testing.T, *fixture) {}},
		{"tools directory without module", func(_ *testing.T, f *fixture) {
			f.write("tools/README.md", "")
		}},
		{"module linked outside repository", func(t *testing.T, f *fixture) {
			if err := os.MkdirAll(filepath.Join(f.root, "tools"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "go.mod"), filepath.Join(f.root, "tools/go.mod")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			in := familyInput()
			in["generate"] = []string{"go", "run", "generators/shards/main.go", "{shard}"}
			f.model["inputs"] = []fields{in}
			f.write("generators/shards/main.go", "package main\n")
			tc.setup(t, f)

			if pin, ok := generatorPinFor(f.root, "go"); ok || pin.path != "" {
				t.Fatalf("generatorPinFor = (%+v, %v), want zero pin and false", pin, ok)
			}

			f.write("go", "#!/bin/sh\n")
			f.save()
			var checked []string
			if _, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) }); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(checked, "tools/go.mod") {
				t.Fatalf("missing Go pin recorded tools/go.mod: %v", checked)
			}
			byModel, err := ValidationInputsByModel(t.Context(), f.root)
			if err != nil {
				t.Fatal(err)
			}
			if len(byModel) != 1 {
				t.Fatalf("models = %v", byModel)
			}
			for _, read := range byModel[0].Paths {
				if read.Role == "generator tool pin" || read.Path == "tools/go.mod" {
					t.Fatalf("missing Go pin manufactured a tool pin read: %v", byModel[0].Paths)
				}
			}
			if !slices.Contains(byModel[0].Paths, ReadPath{"go", "generator program"}) {
				t.Fatalf("missing repository generator program read: %v", byModel[0].Paths)
			}
		})
	}
}

func TestGoRunOfAPackageIsRefusedForAFamily(t *testing.T) {
	for _, tc := range []struct {
		name     string
		generate []string
		field    string
	}{
		{"package directory", []string{"go", "run", "./generators/shards", "{shard}"}, "inputs[0].generate[2]"},
		{"package pattern", []string{"go", "run", "./generators/...", "{shard}"}, "inputs[0].generate[2]"},
		{"import path", []string{"go", "run", "example.com/x/gen", "{shard}"}, "inputs[0].generate[2]"},
		{"versioned import path", []string{"go", "run", "example.com/x/gen@v1.0.0", "{shard}"}, "inputs[0].generate[2]"},
		{"dot package", []string{"go", "run", ".", "{shard}"}, "inputs[0].generate[2]"},
		{"missing go file", []string{"go", "run", "generators/shards/missing.go", "{shard}"}, "inputs[0].generate[2]"},
		{"missing second go file", []string{"go", "run", "generators/shards/main.go", "generators/shards/missing.go", "{shard}"}, "inputs[0].generate[3]"},
		{"package after a flag", []string{"go", "run", "-tags=model", "./generators/shards", "{shard}"}, "inputs[0].generate[3]"},
		{"package after value flag", []string{"go", "run", "-tags", "tools", "./generators/shards", "{shard}"}, "inputs[0].generate[4]"},
		{"import path after value flag", []string{"go", "run", "-tags", "tools", "example.com/x/gen", "{shard}"}, "inputs[0].generate[4]"},
		{"package after a value naming a file", []string{"go", "run", "-modfile", "go.mod", "./generators/shards", "{shard}"}, "inputs[0].generate[4]"},
		{"import path after double-dash value flag", []string{"go", "run", "--exec", "/bin/env", "example.com/x/gen", "{shard}"}, "inputs[0].generate[4]"},
		{"import path after flag terminator", []string{"go", "run", "-race", "--", "example.com/x/gen", "{shard}"}, "inputs[0].generate[4]"},
		{"import path after a leading -C", []string{"go", "-C", ".", "run", "example.com/x/gen", "{shard}"}, "inputs[0].generate[4]"},
		{"import path after a leading -C=", []string{"go", "-C=.", "run", "example.com/x/gen", "{shard}"}, "inputs[0].generate[3]"},
		{"import path after a leading --C", []string{"go", "--C", ".", "run", "example.com/x/gen", "{shard}"}, "inputs[0].generate[4]"},
		{"package directory after a leading -C", []string{"go", "-C", "generators", "run", "./shards", "{shard}"}, "inputs[0].generate[4]"},
		{"file outside the leading -C directory", []string{"go", "-C", "generators", "run", "generators/shards/main.go", "{shard}"}, "inputs[0].generate[4]"},
		{"file outside the run -C directory", []string{"go", "run", "-C", "generators", "generators/shards/main.go", "{shard}"}, "inputs[0].generate[4]"},
		{"-C directory leaving the repository", []string{"go", "-C", "../repository", "run", "generators/shards/main.go", "{shard}"}, "inputs[0].generate[4]"},
		{"control: files after a flag", []string{"go", "run", "-tags=model", "generators/shards/main.go", "{shard}"}, ""},
		{"control: files after value flag", []string{"go", "run", "-tags", "tools", "generators/shards/main.go", "{shard}"}, ""},
		{"control: value naming a directory", []string{"go", "run", "-tags", "generators", "generators/shards/main.go", "{shard}"}, ""},
		{"control: files after bool and value flags", []string{"go", "run", "-race", "-tags", "tools", "--", "generators/shards/main.go", "{shard}"}, ""},
		{"control: directory after the file", []string{"go", "run", "generators/shards/main.go", "generators", "{shard}"}, ""},
		{"control: file in the leading -C directory", []string{"go", "-C", "generators", "run", "shards/main.go", "{shard}"}, ""},
		{"control: file in the leading -C= directory", []string{"go", "-C=generators", "run", "shards/main.go", "{shard}"}, ""},
		{"control: file in the run -C directory", []string{"go", "run", "-C=generators", "shards/main.go", "{shard}"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := goGeneratorFixture(t, tc.generate...)
			if tc.field == "" {
				f.valid(1)
				return
			}
			f.refused(tc.field, "go run cannot build this package")
		})
	}
}
