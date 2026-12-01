package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func replacementFixture(t *testing.T) (*session, manifest.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	file(t, s.Root, "mod/go.mod", "module example.com/checks\n\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace (\n example.com/lib => ../lib\n example.com/remote => example.com/fork v1.0.0\n)\n")
	file(t, s.Root, "lib/go.mod", "module example.com/lib\n\ngo 1.23\n")
	file(t, s.Root, "lib/lib.go", "package lib\nfunc Value() int { return 1 }\n")
	file(t, s.Root, "go.work", "go 1.27.3\nuse (\n ./mod\n ./lib\n)\n")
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

func TestNestedModelCommandHasItsSourcesAndInputs(t *testing.T) {
	s, m := replacementFixture(t)
	file(t, s.Root, "tools/go.mod", "module example.com/tools\ngo 1.27.3\n")
	file(t, s.Root, "tools/models/main.go", `package main
import("os";"path/filepath")
func main(){for _,p:=range []string{"tests/models/manifest.json",".github/actions/install-model-tools/install.sh",".github/scripts/ci-tools.sh",".github/ci-tools.yaml"}{if _,err:=os.Stat(filepath.Join("..",p));err!=nil{panic(err)}}}
`)
	for _, p := range []string{manifest.Path, ".github/actions/install-model-tools/install.sh", ".github/scripts/ci-tools.sh"} {
		file(t, s.Root, p, "input\n")
	}
	// Run the nested command from its real module, through the generated workspace.
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	env["GOWORK"] = filepath.Join(tree, "go.work")
	out := checker.Capture(t.Context(), checker.Command{Args: []string{"go", "run", "./models"}, Dir: filepath.Join(tree, "tools"), Env: env})
	if out.Incomplete() || out.Code != 0 {
		t.Fatalf("nested command: %+v", out)
	}
}

func TestGoTreeCarriesModelControlInputs(t *testing.T) {
	s, m, _ := fixture(t)
	for _, p := range []string{manifest.Path, ".github/actions/install-model-tools/install.sh", ".github/scripts/ci-tools.sh"} {
		file(t, s.Root, p, "control input")
	}
	tree, err := s.tree(t.Context(), m, treeOptions{test: &m.GoTests[0]})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{manifest.Path, ".github/actions/install-model-tools/install.sh", ".github/scripts/ci-tools.sh"} {
		data, err := os.ReadFile(filepath.Join(tree, p))
		if err != nil || string(data) != "control input" {
			t.Errorf("missing model-control input %s: %s (%v)", p, data, err)
		}
	}
}

func TestWorkspaceRaisesVersionForReplacementModule(t *testing.T) {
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
