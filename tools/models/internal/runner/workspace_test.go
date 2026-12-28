package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
)

func replacementFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\n\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace (\n example.com/lib => ../lib\n example.com/remote => example.com/fork v1.0.0\n)\n")
	file(t, s.Root, "lib/go.mod", "module example.com/lib\n\ngo 1.23\n")
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	file(t, s.Root, "go.work", "go 1.27.3\nuse ./mod\n")
	file(t, s.Root, "go.work.sum", "")
	file(t, s.Root, "mod/checks/main_test.go", `package checks
import("testing";"example.com/lib")
func TestLib(t *testing.T) { if lib.Value()!=1 { t.Fatal("replacement changed") } }
`)
	m.GoTests[0].Run = "^TestLib$"
	m.GoTests[0].Tags = nil
	s.Capture = checker.Capture
	s.Packages = (&selection.Packages{Root: s.Root, Run: checker.Capture}).List
	return s, m
}

func TestModelTreeRewritesOnlyItsPrivateWorkspace(t *testing.T) {
	s, m, _ := fixture(t)
	const original = "go 1.27.3\n\nuse ./mod // the source workspace\n"
	path := filepath.Join(s.Root, "go.work")
	if err := os.WriteFile(path, []byte(original), 0o444); err != nil {
		t.Fatal(err)
	}

	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(tree, "go.work")
	data, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	if want := "go 1.27.3\n\nuse (\n\t\"./mod\"\n)\n"; string(data) != want {
		t.Errorf("generated workspace = %q, want %q", data, want)
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{
		{path, 0o444},
		{copied, 0o600},
	} {
		info, err := os.Stat(item.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != item.mode {
			t.Errorf("mode of %s = %04o, want %04o", item.path, got, item.mode)
		}
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Errorf("source workspace changed to %q", data)
	}
}
