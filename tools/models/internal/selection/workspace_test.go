package selection

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestReplacementAndRootWorkspaceChangesSelectModel(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	write("app/checks/check_test.go", "package checks\nimport(\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T){lib.F()}\n")
	write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	write("lib/lib.go", "package lib\nimport _ \"embed\"\n//go:embed data/file.txt\nvar s string\nfunc F(){}\n")
	write("lib/data/file.txt", "embedded\n")
	p := &Packages{Root: root, Run: checker.Capture}
	packages, err := p.List(t.Context(), manifest.GoTest{Module: "app", Package: "checks"})
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || !slices.Equal(packages["lib"], []string{"data/file.txt"}) {
		t.Fatalf("actual compiled dependencies and embeds: %v", packages)
	}
	if _, ok := packages["app/checks"]; !ok {
		t.Fatalf("tested package missing from discovery: %v", packages)
	}
	model := Model{Model: manifest.Model{ID: "example", Dir: "models/example", GoTests: []manifest.GoTest{{Module: "app", Package: "checks"}}}}
	for _, tc := range []struct {
		path string
		want int
	}{{"lib/lib.go", 1}, {"lib/data/file.txt", 1}, {"go.work", 1}, {"go.work.sum", 1}, {"elsewhere/file.go", 0}} {
		var stderr bytes.Buffer
		got := Changed(t.Context(), root, []Model{model}, []string{tc.path}, p.List, &stderr)
		if len(got) != tc.want || stderr.Len() != 0 {
			t.Errorf("%s selected %+v, want %d, warnings: %s", tc.path, got, tc.want, &stderr)
		}
	}
}
