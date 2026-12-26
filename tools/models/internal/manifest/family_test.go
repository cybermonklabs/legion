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

func TestGoGeneratorUsesRootModulePin(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	in["generate"] = []string{"go", "run", "./generators/shards", "{shard}"}
	f.model["inputs"] = []fields{in}
	f.write("go.mod", "module example.com/root\ngo 1.23\n")
	f.save()
	var checked []string
	catalog, err := load(t.Context(), f.root, func(path string) { checked = append(checked, path) })
	if err != nil {
		t.Fatal(err)
	}
	if got := catalog.Models()[0].Inputs[0].Generate; !slices.Equal(got, []string{"go", "run", "./generators/shards", "{shard}"}) {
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
