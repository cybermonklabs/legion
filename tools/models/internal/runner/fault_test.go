package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestMissingGoFaultPatchDoesNotMakeTree(t *testing.T) {
	s, m := searchFixture(t)
	f := manifest.Fault{Name: "missing", Patch: "missing.patch"}
	rows := s.goFault(t.Context(), *m, f, manifest.GoTest{}, "", "", manifest.Depth{}, report.Row{Verdict: verdict.Verdict{Status: verdict.Pass}})
	row := rows[0]
	if row.Fault != "missing" || row.Verdict.Status != verdict.NoResult || row.Elapsed != nil || !strings.Contains(row.Verdict.Detail, "missing.patch") {
		t.Fatal(row)
	}
	if trees, err := filepath.Glob(filepath.Join(s.work, "tree-*")); err != nil || len(trees) != 0 {
		t.Fatalf("scratch trees: %v %v", trees, err)
	}
}

func TestSuccessfulExitWithLeanProofErrorDoesNotCatchFault(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build"}
	path := "patches/proof.patch"
	file(t, r.Root, "lean/Proofs.lean", "theorem T1 : True := by\n  trivial\n")
	file(t, r.Root, path, "--- a/lean/Proofs.lean\n+++ b/lean/Proofs.lean\n@@ -1,2 +1,2 @@\n theorem T1 : True := by\n-  trivial\n+  fail\n")
	m.Faults = []manifest.Fault{{Name: "broken-proof", Patch: path, Violates: "T1"}}
	proofError := checker.Output{Text: "error: Proofs.lean:2:2: unsolved goals\n", Elapsed: new(2 * time.Second)}
	r.Capture = func(context.Context, checker.Command) checker.Output { return proofError }
	run(t, r, []selection.Model{m}, Options{Depth: "ci"}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 build: build failed in T1") || strings.Contains(stdout.String(), "fault broken-proof") {
		t.Fatal(stdout)
	}
	stdout.Reset()
	m.Stages = append(m.Stages, "axioms")
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
			if err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			if strings.Contains(string(proof), "  fail\n") {
				if !manifest.RegularFile(filepath.Join(c.Dir, ".lake/build/bin/airlock-model")) {
					t.Error("fault tree was not warm")
				}
				return proofError
			}
			return lakeOutput(t, c)
		case "bash":
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		default:
			t.Error(c.Args)
			return checker.Output{}
		}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Jobs: 1}, 1)
	if !strings.Contains(stdout.String(), "NORESULT airlock T1 fault broken-proof build: build failed in T1 [backend=") ||
		!strings.Contains(stdout.String(), "build fault broken-proof (none): 2.0s") {
		t.Fatal(stdout)
	}
}

func TestLeanFaultThatChangesOnlyTheAxiomsScriptIsNotCaught(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Properties = m.Properties[:1]
	m.Stages = []string{"build", "axioms"}
	file(t, r.Root, "scripts/axioms.sh", "lake env lean Axioms.lean\n")
	file(t, r.Root, "patches/driver.patch", "--- a/scripts/axioms.sh\n+++ b/scripts/axioms.sh\n@@ -1 +1 @@\n-lake env lean Axioms.lean\n+echo faked sorry\n")
	m.Faults = []manifest.Fault{{Name: "driver-only", Patch: "patches/driver.patch", Violates: "T1"}}
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			return lakeOutput(t, c)
		case "bash":
			script, err := os.ReadFile(c.Args[1])
			if err != nil {
				t.Error(err)
			}
			if strings.Contains(string(script), "faked sorry") {
				return checker.Output{Text: "'Airlock.T1' depends on axioms: [sorryAx]\n", Code: 1}
			}
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		default:
			t.Error(c.Args)
			return checker.Output{}
		}
	}
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Jobs: 1}, 1)
	if !strings.Contains(stdout.String(), "FAIL airlock T1 fault driver-only axioms: fault escaped: Airlock.T1 axioms: none") {
		t.Fatal(stdout)
	}
}
