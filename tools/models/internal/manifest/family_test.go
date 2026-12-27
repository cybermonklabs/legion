package manifest

import (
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
	if len(byModel) != 1 || !slices.Contains(byModel[0].Paths, ReadPath{"go.mod", "generator tool pin"}) {
		t.Fatalf("generator validation inputs omit the root Go pin: %v", byModel)
	}
	f.write("go.mod", "module example.com/root\n")
	f.refused("inputs[0].generate[0]", "pinned tool")
}

func TestGoRunOfAPackageIsRefusedForAFamily(t *testing.T) {
	for _, tc := range []struct {
		name     string
		generate []string
		field    string
	}{
		{"package directory", []string{"go", "run", "./generators/shards", "{shard}"}, "inputs[0].generate[2]"},
		{"package pattern", []string{"go", "run", "./generators/...", "{shard}"}, "inputs[0].generate[2]"},
		{"package after a flag", []string{"go", "run", "-tags=model", "./generators/shards", "{shard}"}, "inputs[0].generate[3]"},
		{"control: files after a flag", []string{"go", "run", "-tags=model", "generators/shards/main.go", "{shard}"}, ""},
		{"control: directory after the file", []string{"go", "run", "generators/shards/main.go", "generators", "{shard}"}, ""},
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
