package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestFaultVerdictsPrintInManifestOrder(t *testing.T) {
	s, m := searchFixture(t)
	m.Faults = []manifest.Fault{{Name: "first"}, {Name: "second"}}
	s.options.Jobs = 2
	s.results.Models = []selection.Model{selected(*m, "simulate")}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	secondFinished := make(chan struct{})
	tasks := make(faultTasks)
	for _, f := range slices.Backward(m.Faults) {
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			if f.Name == "first" {
				select {
				case <-secondFinished:
				case <-ctx.Done():
					t.Error("second fault could not run concurrently")
				}
			} else {
				defer close(secondFinished)
			}
			return unmetered(report.Row{Model: m.ID, Property: "mutex", Fault: f.Name, Stage: "simulate", Verdict: verdict.Verdict{Status: verdict.Fail, Detail: "escaped"}})
		}
	}
	s.runFaults(ctx, *m, tasks, 1, nil)
	first, second := s.results.Rows[0].Line(), s.results.Rows[1].Line()
	stdout := fmt.Sprint(s.Stdout)
	if !strings.Contains(first, "fault first ") || !strings.Contains(second, "fault second ") || stdout != first+"\n"+second+"\n" {
		t.Fatal(stdout)
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range reportEvents(t, path) {
		if strings.Contains(e.Output, " fault ") {
			lines = append(lines, strings.TrimSuffix(e.Output, "\n"))
		}
	}
	if !slices.Equal(lines, []string{first, second}) {
		t.Fatal(lines)
	}
	summary := s.results.Summary()
	i, j := strings.Index(summary, "fault `first`"), strings.Index(summary, "fault `second`")
	if i < 0 || j <= i || !strings.Contains(summary, "`mutex`: not decided by this run.") {
		t.Fatal(summary)
	}
}

func TestGoFaultsReuseExecutableOrKeepWarmBuildAndDoNotKeepEvents(t *testing.T) {
	r, m, stdout := leanFixture(t)
	m.Stages = []string{"go-tests"}
	m.Properties = []manifest.Property{{Name: "agrees", Kind: "hold", GoTest: "comparison"}}
	m.GoTests = []manifest.GoTest{{Name: "comparison", Module: "lean", Package: ".", Run: "^TestComparison$", Fuzz: "FuzzComparison"}}
	m.Depths["ci"] = manifest.Depth{Fuzz: "3s"}
	m.Code = []string{"code/logic.go"}
	file(t, r.Root, "lean/go.mod", "go 1.27.3\n")
	for _, tc := range []struct{ name, target string }{{"go-only", "code/logic.go"}, {"lean-model", "lean/Proofs.lean"}} {
		f := faultPatch(t, &session{Runner: r}, tc.name, tc.target, "baseline", tc.name)
		f.Violates = "agrees"
		m.Faults = append(m.Faults, f)
	}
	var baseline string
	const exe = ".lake/build/bin/airlock-model"
	r.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch c.Args[0] {
		case "git":
			return checker.Capture(ctx, c)
		case "lake":
			if baseline == "" {
				baseline = filepath.Join(c.Dir, exe)
				file(t, c.Dir, exe, "")
			} else {
				proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
				if err != nil {
					t.Error(err)
					return checker.Output{Code: 1}
				}
				if !manifest.RegularFile(filepath.Join(c.Dir, exe)) || string(proof) != "lean-model\n" {
					t.Error("rebuilt without warm .lake or the patched proof")
				}
			}
			return checker.Output{Text: "Build completed successfully.\n", Elapsed: new(1500 * time.Millisecond)}
		case "go":
			if c.Args[1] == "list" {
				return checker.Output{Text: goPackage + "\n", Elapsed: new(250 * time.Millisecond)}
			}
			if slices.Contains(c.Args, "-fuzz") {
				t.Error("fault ran fuzz")
			}
		default:
			t.Error(c.Args)
		}
		proof, err := os.ReadFile(filepath.Join(c.Dir, "Proofs.lean"))
		if err != nil {
			t.Error(err)
			return checker.Output{Code: 1}
		}
		code, err := os.ReadFile(filepath.Join(filepath.Dir(c.Dir), "code/logic.go"))
		if err != nil {
			t.Error(err)
			return checker.Output{Code: 1}
		}
		want := baseline
		if string(proof) == "lean-model\n" {
			want = filepath.Join(c.Dir, exe)
		} else if manifest.RegularFile(filepath.Join(c.Dir, exe)) {
			t.Error("copied executable for Go-only run")
		}
		if c.Env["MODEL_EXE"] != want || !manifest.RegularFile(want) {
			t.Errorf("exe: %q want %q", c.Env["MODEL_EXE"], want)
		}
		if string(proof) == "baseline\n" && string(code) == "baseline\n" {
			return checker.Output{Text: goEvents("TestComparison", "pass"), Elapsed: new(2 * time.Second)}
		}
		return checker.Output{Text: goEvents("TestComparison", "fail"), Code: 1, Elapsed: new(2 * time.Second)}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	run(t, r, []selection.Model{m}, Options{Depth: "ci", Report: path, Jobs: 1}, 0)
	data := stdout.String()
	for _, token := range []string{"PASS airlock agrees fault go-only go-tests: caught:", "PASS airlock agrees fault lean-model go-tests: caught:", "go-tests fault go-only (run=^TestComparison$): 2.2s", "go-tests fault lean-model (run=^TestComparison$): 3.8s"} {
		if !strings.Contains(data, token) {
			t.Fatal(data)
		}
	}
	count := 0
	for _, e := range reportEvents(t, path) {
		if e.Package == goPackage {
			count++
			if e.Action == "fail" {
				t.Fatal(e)
			}
		}
	}
	if count != 5 {
		t.Fatalf("baseline Go events: %d", count)
	}
}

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
