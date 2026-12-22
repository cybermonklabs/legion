package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func replacementFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\n\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace (\n example.com/lib => ../lib\n example.com/remote => example.com/fork v1.0.0\n)\n")
	file(t, s.Root, "lib/go.mod", "module example.com/lib\n\ngo 1.23\n")
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	// A module the workspace used would stand over the replacements these tests follow.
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

func TestTreeRefusesReplacementOutsideRepository(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.22\nreplace example.com/lib => ../../outside\n")
	// Package discovery can fail independently; the tree must reject the replace itself.
	s.Packages = func(context.Context, manifest.GoTest) (map[string][]string, error) { return nil, nil }
	_, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("expected replacement refusal, got %v", err)
	}
}

func TestGoTreeCarriesModelControlInputs(t *testing.T) {
	s, m, _ := fixture(t)
	inputs := map[string]string{
		manifest.Path: `{"schema":1,"models":[]}`,
		".github/actions/install-model-tools/install.sh": "control input",
		".github/scripts/ci-tools.sh":                    "control input",
	}
	for p, content := range inputs {
		file(t, s.Root, p, content)
	}
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	for p, content := range inputs {
		data, err := os.ReadFile(filepath.Join(tree, p))
		if err != nil || string(data) != content {
			t.Errorf("missing model-control input %s: %s (%v)", p, data, err)
		}
	}
}
