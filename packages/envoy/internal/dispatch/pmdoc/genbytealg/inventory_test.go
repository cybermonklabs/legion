package genbytealg

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSourceInventoryFindsFunctionBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		bodies       bool
	}{
		{"interfaces and constants", "package fixture\nimport \"io\"\ntype Reader interface { io.Reader }\nconst Limit = 8\n", false},
		{"variable", "package fixture\nvar Limit = 8\n", false},
		{"function", "package fixture\nfunc Walk() {}\n", true},
		{"method", "package fixture\ntype Value int\nfunc (Value) Walk() {}\n", true},
		{"function literal", "package fixture\nvar Walk = func() {}\n", true},
		{"native declaration", "package fixture\nfunc Walk()\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(tc.source), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := inspectStdSources(listedPackage{Dir: dir, GoFiles: []string{"fixture.go"}})
			if err != nil || got.Bodies != tc.bodies || len(got.Files) != 1 {
				t.Fatalf("source inventory = %+v, %v; want bodies %t and one selected file", got, err, tc.bodies)
			}
		})
	}
}

func TestSourceInventoryUsesOnlySelectedBuildFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, source := range map[string]string{
		"selected.go": "package fixture\nconst Limit = 8\n",
		"ignored.go":  "package fixture\nfunc Walk() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := inspectStdSources(listedPackage{Dir: dir, GoFiles: []string{"selected.go"}})
	if err != nil || got.Bodies || !slices.Equal(got.Files, []string{"selected.go"}) {
		t.Fatalf("ignored build input affected the inventory: %+v, %v", got, err)
	}
	if _, err := inspectStdSources(listedPackage{Dir: dir, GoFiles: []string{"missing.go"}}); err == nil {
		t.Fatal("missing selected source accepted")
	}
}
