package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
	"github.com/cybermonklabs/legion/tools/models/internal/selection"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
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

func TestTreeCopiesEachLocalReplacementAndOwnWorkspace(t *testing.T) {
	s, m := replacementFixture(t)
	for _, p := range []string{manifest.Path, ".github/actions/install-model-tools/install.sh", ".github/scripts/ci-tools.sh"} {
		file(t, s.Root, p, "input\n")
	}
	file(t, s.Root, manifest.Path, `{"schema":1,"models":[]}`)
	baseline, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"lib/go.mod", "lib/lib.go", "go.work", "go.work.sum", manifest.Path, ".github/actions/install-model-tools/install.sh", ".github/scripts/ci-tools.sh"} {
		if !manifest.RegularFile(filepath.Join(baseline, p)) {
			t.Errorf("scratch tree missing %s", p)
		}
	}
	if _, err := os.Stat(filepath.Join(baseline, "fork")); !os.IsNotExist(err) {
		t.Errorf("remote replacement copied: %v", err)
	}
	work, _ := os.ReadFile(filepath.Join(baseline, "go.work"))
	if !strings.Contains(string(work), "go 1.27.3") {
		t.Errorf("workspace version: %s", work)
	}
	// An inherited workspace must not make a fault run against the baseline.
	s.env["GOWORK"] = filepath.Join(baseline, "go.work")
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", baseline, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("baseline: %+v %v", row, err)
	}
	f := manifest.Fault{Name: "replace-value", Patch: "patches/replace-value.patch"}
	file(t, s.Root, f.Patch, "--- a/lib/lib.go\n+++ b/lib/lib.go\n@@ -1,2 +1,2 @@\n package lib\n-func Value() int { return 1 }\n+func Value() int { return 2 }\n")
	f.Violates = "agrees"
	rows := s.goFault(t.Context(), m, f, m.GoTests[0], "", "", manifest.Depth{}, row)
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.Pass {
		t.Fatalf("patched replacement not caught: %+v", rows)
	}
}

// lib, which the test's module reaches through a replacement, replaces a
// module with a directory that does not exist and another with one that does.
// Go reads neither replacement, so the Go test passes as in the source, and the
// tree holds neither target.
func TestTreeLeavesOutTheReplacementsOfANonMember(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib/go.mod", "module example.com/lib\n\ngo 1.23\n\nreplace example.com/unrelated => ../missing\n\nreplace example.com/other => ../other\n")
	file(t, s.Root, "other/go.mod", "module example.com/other\n\ngo 1.23\n")
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("a Go test whose replacement target replaces a module with a missing directory: %+v %v, want PASS as Go builds it", row.Verdict, err)
	}
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tree)
	if _, err := os.Stat(filepath.Join(tree, "other")); !os.IsNotExist(err) {
		t.Errorf("the tree holds other, which no build reads: %v", err)
	}
}

// Go applies a go.work replacement over a go.mod replacement of the same
// module, so the scratch tree runs the Go test against the module the real
// build uses, not the one go.mod names.
func TestTreeTestsTheModuleTheWorkspaceReplacementNames(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	file(t, s.Root, "fork/go.mod", "module example.com/lib\ngo 1.23\n")
	file(t, s.Root, "fork/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	file(t, s.Root, "go.work", "go 1.27.3\n\nuse ./mod\n\nreplace example.com/lib => ./fork\n")
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("the scratch tree did not build against the go.work replacement: %+v %v", row, err)
	}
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

func TestGoImportIgnoresColdDownloadChatter(t *testing.T) {
	s, m, _ := fixture(t)
	m.GoTests[0].Run = "^TestComparison$"
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[1] == "list" {
			if !c.SplitStderr {
				return checker.Output{Text: "go: downloading dependency v1.0.0\n" + goPackage + "\n"}
			}
			return checker.Output{Text: goPackage + "\n", Stderr: "go: downloading dependency v1.0.0\n"}
		}
		return checker.Output{Text: goEvents("TestComparison", "pass")}
	}
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("cold-cache import: %+v %v", row, err)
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

// The root go.work and the test module are at go 1.22, below lib, the
// replacement target, at 1.23. Go builds it, and so does the tree, whose
// go.work takes the members' go line.
func TestWorkspaceBelowAReplacementModulesVersionBuilds(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "go.work", "go 1.22\n")
	row, err := s.checkGo(t.Context(), m, m.GoTests[0], "", manifest.Depth{}, false)
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("workspace below replacement's Go version: %+v %v", row, err)
	}
}

func TestAbsoluteReplacementUsesScratchCopy(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => "+filepath.Join(s.Root, "lib")+"\n")
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 2 }\n")
	row, err := s.goInTree(t.Context(), m, m.GoTests[0], "", tree, manifest.Depth{}, report.Row{Model: m.ID, Stage: "go-tests"}, "^TestLib$", "")
	if err != nil || row.Verdict.Status != verdict.Pass {
		t.Fatalf("absolute replacement read the source tree: %+v %v", row, err)
	}
}
