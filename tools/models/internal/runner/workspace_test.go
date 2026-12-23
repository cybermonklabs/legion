package runner

import (
	"errors"
	"os"
	"path/filepath"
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

func TestDeclaredLegGoTreeCopiesOnlyItsModelInputs(t *testing.T) {
	s, m, _ := fixture(t)
	const selected = "selected/fixture.txt"
	const unrelated = "foreign/fixture.txt"
	file(t, s.Root, selected, "selected")
	file(t, s.Root, unrelated, "unrelated")
	file(t, s.Root, manifest.Path, `{"schema":1,"models":[
		{"id":"fixture","kind":"quint","dir":"model","code":["selected/fixture.txt"],"faults":[],"inputs":[]},
		{"id":"other","kind":"quint","dir":"other","code":["foreign/fixture.txt"],"faults":[],"inputs":[]}
	]}`)
	for _, tc := range []struct {
		name string
		leg  *selection.Leg
	}{
		{name: "full catalog"},
		{name: "declared leg", leg: &selection.Leg{Model: m.ID, ID: m.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.options.DeclaredInputLeg = tc.leg
			tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(filepath.Join(tree, selected)); err != nil || string(got) != "selected" {
				t.Fatalf("selected input = %q (%v)", got, err)
			}
			got, err := os.ReadFile(filepath.Join(tree, unrelated))
			if tc.leg == nil {
				if err != nil || string(got) != "unrelated" {
					t.Fatalf("full catalog unrelated input = %q (%v)", got, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("declared leg unrelated input = %q (%v), want it absent", got, err)
			}
		})
	}
}
