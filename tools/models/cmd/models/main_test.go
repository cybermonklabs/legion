package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/runner"
)

func command(t *testing.T, root string, args []string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(root, args, &stdout, &stderr)
	if code != wantCode || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Fatalf("%v = (%d, %q, %q), want (%d, %q, %q)", args, code, stdout.String(), stderr.String(), wantCode, wantOut, wantErr)
	}
}

var stageStamp = regexp.MustCompile(`(?m)^models: \S+: stage .+ (started|ended) at \d\d:\d\d:\d\d\.\d{3}Z \(\+\d+\.\ds(, \d+\.\ds wall)?\)\n`)

func unstamped(stderr fmt.Stringer) string { return stageStamp.ReplaceAllString(stderr.String(), "") }

func TestCPUsPrintsTheRunnersCount(t *testing.T) {
	previous := runner.CPUs
	runner.CPUs = max(runtime.NumCPU(), runtime.GOMAXPROCS(0)) + 3
	t.Cleanup(func() { runner.CPUs = previous })
	command(t, t.TempDir(), []string{"cpus"}, 0, strconv.Itoa(runner.CPUs)+"\n", "")
	command(t, t.TempDir(), []string{"cpus", "extra"}, 2, "", "models: unknown command \"extra\" for \"models cpus\"\n")
}

func TestValidateCommandStatus(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, manifest.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema": 1, "models": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	command(t, root, []string{"validate"}, 0, "manifest: valid (0 models)\n", "")
	if err := os.WriteFile(path, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	command(t, root, []string{"validate"}, 2, "", "manifest: expected an object\n")
}

func TestValidateRefusesBazelFaultTargetsOtherThanTheManifestFaults(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"faults":[]`, `"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex"}]`, 1)
	root := runRepo(t, catalog)
	patch := "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -1 +1 @@\n-module lock { invariant mutex = true }\n+module lock { invariant mutex = false }\n"
	srcdir := t.TempDir()
	for name, content := range map[string]string{
		filepath.Join(root, "model/fault.patch"):  patch,
		filepath.Join(srcdir, "_main/same.json"):  `{"model": "lock", "faults": ["break-mutex"]}`,
		filepath.Join(srcdir, "_main/extra.json"): `{"model": "lock", "faults": ["break-mutex", "stale"]}`,
		filepath.Join(srcdir, "_main/none.json"):  `{"model": "lock", "faults": []}`,
		filepath.Join(srcdir, "_main/other.json"): `{"model": "other", "faults": []}`,
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TEST_SRCDIR", srcdir)
	t.Setenv(bazelFaultsKey, "_main/same.json")
	command(t, root, []string{"validate"}, 0, "manifest: valid (1 models)\n", "")
	for list, want := range map[string]string{
		"_main/extra.json": "manifest: models[0] (lock).faults: its Bazel fault targets are [break-mutex, stale] and the manifest's faults are [break-mutex]; give each manifest fault one target and no other\n",
		"_main/none.json":  "manifest: models[0] (lock).faults: its Bazel fault targets are [] and the manifest's faults are [break-mutex]; give each manifest fault one target and no other\n",
		"_main/other.json": "manifest: " + filepath.Join(srcdir, "_main/other.json") + " lists the Bazel fault targets of \"other\", a model the manifest does not hold\n",
	} {
		t.Setenv(bazelFaultsKey, "_main/same.json "+list)
		command(t, root, []string{"validate"}, 2, "", want)
	}
}

func TestListCommands(t *testing.T) {
	root := t.TempDir()
	catalog := lockCatalog
	const listOutput = `lock (quint): model
  id: "lock"
  kind: "quint"
  protocol: "A lock."
  owner: "DEMO-1"
  dir: "model"
  code: []
  quint: {"main": "lock.qnt", "module": "lock", "tests": []}
  properties: [{"name": "mutex", "kind": "hold"}]
  faults: []
  depths: {"ci": {"limit": "1m", "simulate": {"seed": "0", "samples": 1, "steps": 1}}, "deep": {"simulate": {"samples": 1, "steps": 1}}}
  inputs: []
  go_tests: []
`
	var jsonOutput bytes.Buffer
	if err := json.Indent(&jsonOutput, []byte(catalog), "", "  "); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		manifest.Path:     catalog,
		"model/README.md": "",
		"model/lock.qnt":  "module lock { invariant mutex = true }\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		args []string
		out  string
	}{
		{[]string{"list"}, listOutput},
		{[]string{"list", "--json"}, jsonOutput.String() + "\n"},
	} {
		t.Run(strings.Join(row.args, " "), func(t *testing.T) {
			command(t, root, row.args, 0, row.out, "")
		})
	}
}

func TestReadsPrintsEachModelsInputsAsJSON(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"faults":[]`, `"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex"}]`, 1)
	root := runRepo(t, catalog)
	patch := "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -1 +1 @@\n-module lock { invariant mutex = true }\n+module lock { invariant mutex = false }\n"
	if err := os.WriteFile(filepath.Join(root, "model/fault.patch"), []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = `{
  "lock": [
    {
      "path": "model",
      "role": "model directory"
    },
    {
      "path": "model/fault.patch",
      "role": "fault patch"
    },
    {
      "path": "model/lock.qnt",
      "role": "fault patch target"
    }
  ]
}
`
	command(t, root, []string{"reads"}, 0, want, "")
	command(t, runRepo(t, `{"schema":1,"models":[]}`), []string{"reads"}, 0, "{}\n", "")
	command(t, runRepo(t, `[]`), []string{"reads"}, 2, "", "manifest: expected an object\n")
}

const lockCatalog = `{"schema":1,"models":[{"id":"lock","kind":"quint","protocol":"A lock.","owner":"DEMO-1","dir":"model",
		"code":[],"quint":{"main":"lock.qnt","module":"lock","tests":[]},"properties":[{"name":"mutex","kind":"hold"}],
		"faults":[],"depths":{"ci":{"limit":"1m","simulate":{"seed":"0","samples":1,"steps":1}},
		"deep":{"simulate":{"samples":1,"steps":1}}},"inputs":[]}]}`

func runRepo(t *testing.T, catalog string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		manifest.Path:     catalog,
		"tools/go.mod":    "module example.com/tools\n",
		"go.work":         "",
		"model/README.md": "",
		"model/lock.qnt":  "module lock { invariant mutex = true }\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCancellationDuringManifestLoad(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"faults":[]`, `"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex"}]`, 1)
	for _, name := range []string{"validate", "list", "select"} {
		t.Run(name, func(t *testing.T) {
			root := runRepo(t, catalog)
			patch := "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -1 +1 @@\n"
			if err := os.WriteFile(filepath.Join(root, "model/fault.patch"), []byte(patch), 0o600); err != nil {
				t.Fatal(err)
			}
			interruptGitApply(t)
			args := []string{name}
			if name == "select" {
				args = append(args, "--depth", "ci", "--all")
			}
			ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGUSR1)
			defer stop()
			var stdout, stderr bytes.Buffer
			if code := executeContext(ctx, root, args, &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.String() != "models: interrupted\n" {
				t.Fatalf("%v = (%d, %q, %q)", args, code, stdout.String(), stderr.String())
			}
		})
	}
}

func interruptGitApply(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = apply ] || exit 9\nkill -USR1 \"$PPID\"\nexec /bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestRunExitBecomesProcessStatus(t *testing.T) {
	const helper = "MODELS_TEST_RUN_MAIN"
	if os.Getenv(helper) == "1" {
		os.Args = []string{"models", "run", "lock", "--depth", "ci", "--stage", "exhaustive"}
		main()
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunExitBecomesProcessStatus$")
	catalog := strings.Replace(lockCatalog, `"steps":1}},`, `"steps":1},"exhaustive":{"workers":1,"heap":"1G"}},`, 1)
	cmd.Dir = runRepo(t, catalog)
	fakeQuint(t, "#!/bin/sh\nexit 99\n")
	cmd.Env = append(os.Environ(), helper+"=1", "MODELS_JAVA=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 || unstamped(&stderr) != "" {
		t.Fatalf("process = %v, %v; stdout %q, stderr %q", cmd.ProcessState, err, &stdout, &stderr)
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(line, "NOTRUN lock mutex exhaustive:") {
			if !strings.Contains(line, "run the model's Bazel test") ||
				!strings.HasSuffix(line, "completed=no]") || strings.Contains(line, "; time=") {
				t.Fatal(line)
			}
			return
		}
	}
	t.Fatal(stdout.String())
}

func fakeQuint(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "rust-evaluator-v2"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ name, text string }{
		{"quint", script},
		{"quint-row", "quint 1 digest\n"},
		{"evaluator-row", "quint-evaluator 2 digest\n"},
		{"rust-evaluator-v2/quint_evaluator", "#!/bin/sh\nexit 99\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, entry.name), []byte(entry.text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("QUINT", filepath.Join(dir, "quint"))
	t.Setenv("QUINT_HOME", dir)
	t.Setenv("QUINT_ROW", filepath.Join(dir, "quint-row"))
	t.Setenv("QUINT_EVALUATOR_ROW", filepath.Join(dir, "evaluator-row"))
}

func TestRunEnforceLimit(t *testing.T) {
	root := runRepo(t, strings.Replace(lockCatalog, `"limit":"1m"`, `"limit":"50ms"`, 1))
	fakeQuint(t, "#!/bin/sh\nsleep 0.2\nprintf '[ok] No violation found (200ms).\\nChecked invariants: mutex\\n'\n")
	for _, tc := range []struct {
		name   string
		flags  []string
		status int
		row    string
		wall   string
	}{
		{"report only", nil, 0, "PASS lock mutex simulate:", "wall time, ci limit 50ms, over the ci limit)."},
		{"enforce", []string{"--enforce-limit"}, 1, "NORESULT lock mutex simulate: reached the ci limit of 50ms", "wall time, ci limit 50ms)."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"run", "lock", "--depth", "ci", "--stage", "simulate"}, tc.flags...)
			var stdout, stderr bytes.Buffer
			if code := execute(root, args, &stdout, &stderr); code != tc.status || unstamped(&stderr) != "" ||
				!strings.Contains(stderr.String(), "models: lock: stage simulate started at ") ||
				!strings.Contains(stdout.String(), tc.row) || !strings.Contains(stdout.String(), tc.wall) {
				t.Fatalf("%v = (%d, %q, %q)", args, code, &stdout, &stderr)
			}
		})
	}
}

func TestDeepFamilyNeedsRunNumberBeforeStartingTools(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"inputs":[]`, `"inputs":[{"family":"approved","path":"shards/approved_{shard}.qnt","shards":16,"depth":"deep","use":"tlc-main","timeout":"75m"}]`, 1)
	root := runRepo(t, catalog)
	t.Setenv("GITHUB_RUN_NUMBER", "")
	command(t, root, []string{"run", "lock", "--depth", "deep"}, 2, "", "run: deep input families need --run-number or GITHUB_RUN_NUMBER\n")
	t.Setenv("GITHUB_RUN_NUMBER", "12")
	command(t, root, []string{"run", "lock", "--depth", "deep", "--run-number=-1"}, 2, "", "run: expected a nonnegative integer for --run-number or GITHUB_RUN_NUMBER\n")
	t.Setenv("QUINT_ROW", "")
	var stdout, stderr bytes.Buffer
	args := []string{"run", "lock", "--depth", "deep", "--stage", "simulate", "--run-number=-1"}
	if code := execute(root, args, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "NORESULT lock tools:") ||
		strings.Contains(stdout.String(), "family approved") || stderr.Len() != 0 {
		t.Fatalf("%v = (%d, %q, %q)", args, code, &stdout, &stderr)
	}
}
