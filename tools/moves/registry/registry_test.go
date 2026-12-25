package registry_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

func TestRegistryMoves(t *testing.T) {
	if os.Getenv("TEST_SRCDIR") != "" {
		checkDeclared(t)
		return
	}
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if comparison != "none" {
			t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
		}
		t.Skipf("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base, and %s is not read in its place", main)
	}
	ctx := context.Background()
	mode, named := os.LookupEnv("REGISTRY_MODE")
	report, err := registryReport(ctx, ".", mode, named, os.Getenv("REGISTRY_BASE_SHA"), os.Getenv("REGISTRY_HEAD_SHA"))
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] at %s against %s", strings.Join(report.Moves, " "), report.Head, report.Base)
}

func checkDeclared(t *testing.T) {
	t.Helper()
	path := runfile(t, "LEGION_REGISTRY_COMPARISON")
	data := readDeclared(t, path)
	switch data.State {
	case "none":
		t.Skip("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base")
	case "unset":
		t.Fatal("Bazel registry test requires LEGION_BASE_SHA or CI_COMPARISON_KIND=none; use go test for the local origin/main comparison")
	case "base":
		if data.Entries == nil || (data.Mode != "head" && data.Mode != "merged-range") {
			t.Fatalf("missing registry comparisons or unknown mode %q", data.Mode)
		}
	default:
		t.Fatalf("unknown registry comparison state %q", data.State)
	}

	ctx := t.Context()
	var r *gitx.Repo
	if data.ObjectFormat != "" {
		setupMoveTools(t, runfile(t, "LEGION_REGISTRY_MODULES"))
		t.Setenv("PATH", filepath.Dir(runfile(t, "LEGION_REGISTRY_BUN"))+string(os.PathListSeparator)+os.Getenv("PATH"))
		var stopBridge func() error
		ctx, stopBridge = tsbridge.With(tsbridge.WithTypeScript(ctx, runfile(t, "LEGION_REGISTRY_TYPESCRIPT")))
		t.Cleanup(func() {
			if err := stopBridge(); err != nil {
				t.Error(err)
			}
		})
		r = loadTrees(t, filepath.Join(filepath.Dir(path), "trees.pack"), data.ObjectFormat)
	}
	report, err := compareDeclared(ctx, t.Logf, r, data.Entries)
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] in %d %s comparisons", strings.Join(report.Moves, " "), len(data.Entries), data.Mode)
}

func failRegistry(t *testing.T, err error) {
	t.Helper()
	var formatted strings.Builder
	refuse.Print(&formatted, err)
	t.Fatal(strings.TrimSuffix(formatted.String(), "\n"))
}

func childTest(t *testing.T, run string, env ...string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run="+run, "-test.v", "-test.count=1")
	inputs := []string{"CI_COMPARISON_KIND=", "REGISTRY_MODE=", "REGISTRY_BASE_SHA=", "REGISTRY_HEAD_SHA=", "TEST_SRCDIR=", "GO_TEST_RUN_FROM_BAZEL="}
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return slices.ContainsFunc(inputs, func(input string) bool { return strings.HasPrefix(variable, input) })
	}), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRegistryMovesWithNoBase(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "runs.log")
	for _, tool := range []string{"git", "jj"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\necho \"$0 $*\" >> \"$STAND_IN_LOG\"\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	standIns := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "STAND_IN_LOG=" + log}
	runs := func() string {
		raw, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, event := range [][]string{nil, {"REGISTRY_MODE=merged-range", "REGISTRY_BASE_SHA=0123456789abcdef0123456789abcdef01234567", "REGISTRY_HEAD_SHA=89abcdef0123456789abcdef0123456789abcdef"}} {
		out, err := childTest(t, "^TestRegistryMoves$", append(append(standIns, event...), "CI_COMPARISON_KIND=none")...)
		if err != nil || !strings.Contains(out, "--- SKIP: TestRegistryMoves ") || !strings.Contains(out, "this run has no base (CI_COMPARISON_KIND=none)") {
			t.Fatalf("TestRegistryMoves with no base and %q = %v, want a skip naming the missing base:\n%s", event, err, out)
		}
		if got := runs(); got != "" {
			t.Fatalf("TestRegistryMoves with no base and %q ran git or jj:\n%s", event, got)
		}
	}
	if out, err := childTest(t, "^TestRegistryMoves$", standIns...); err == nil || runs() == "" {
		t.Fatalf("TestRegistryMoves with no fact = %v and ran no stand-in, so the stand-ins prove nothing:\n%s", err, out)
	}
	for _, kind := range []string{"commit", "", "NONE"} {
		out, err := childTest(t, "^TestRegistryMoves$", append(standIns, "CI_COMPARISON_KIND="+kind)...)
		if err == nil || !strings.Contains(out, "--- FAIL: TestRegistryMoves ") || !strings.Contains(out, "CI_COMPARISON_KIND is \""+kind+"\"") {
			t.Errorf("TestRegistryMoves with CI_COMPARISON_KIND %q = %v, want a failure naming it:\n%s", kind, err, out)
		}
	}
}

func TestDeclaredRegistryRequiresABaseOrAnExplicitNoBase(t *testing.T) {
	for _, tc := range []struct {
		state, contents, result, reason string
	}{
		{"none", `{"state": "none"}`, "SKIP", "this run has no base"},
		{"unset", `{"state": "unset"}`, "FAIL", "Bazel registry test requires LEGION_BASE_SHA"},
		{"unreadable", "", "FAIL", "comparison.json:"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			dir := t.TempDir()
			if tc.contents != "" {
				if err := os.WriteFile(filepath.Join(dir, "comparison.json"), []byte(tc.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out, err := childTest(t, "^TestRegistryMoves$", "TEST_SRCDIR="+dir, "LEGION_REGISTRY_COMPARISON=comparison.json")
			if (err != nil) != (tc.result == "FAIL") || !strings.Contains(out, "--- "+tc.result+": TestRegistryMoves ") || !strings.Contains(out, tc.reason) {
				t.Fatalf("declared comparison %s = %v, want %s naming %q:\n%s", tc.state, err, tc.result, tc.reason, out)
			}
		})
	}
}
