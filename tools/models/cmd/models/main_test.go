package main

import (
	"bytes"
	"context"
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
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func command(t *testing.T, root string, args []string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(root, args, &stdout, &stderr)
	if code != wantCode || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Fatalf("%v = (%d, %q, %q), want (%d, %q, %q)", args, code, stdout.String(), stderr.String(), wantCode, wantOut, wantErr)
	}
}

// stageStamp is a line the run logs to stderr as one of a model's stages starts or ends.
var stageStamp = regexp.MustCompile(`(?m)^models: \S+: stage .+ (started|ended) at \d\d:\d\d:\d\d\.\d{3}Z \(\+\d+\.\ds(, \d+\.\ds wall)?\)\n`)

// unstamped is stderr without the stage stamps, which a run that ran a check always prints.
func unstamped(stderr fmt.Stringer) string { return stageStamp.ReplaceAllString(stderr.String(), "") }

func TestMissingGitIsAPrerequisiteError(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	command(t, root, []string{"validate"}, 1, "", "models: missing prerequisite: git is not on PATH\n")
}

// cpus prints the count run gives each fuzz target as its workers and its GOMAXPROCS, which a
// script that fuzzes by hand passes on (packages/envoy/scripts/airlock-check.sh). The count is set
// to one Go's own count never gives, so a cpus that printed that count fails on any box.
func TestCPUsPrintsTheRunnersCount(t *testing.T) {
	previous := runner.CPUs
	runner.CPUs = max(runtime.NumCPU(), runtime.GOMAXPROCS(0)) + 3
	t.Cleanup(func() { runner.CPUs = previous })
	command(t, t.TempDir(), []string{"cpus"}, 0, strconv.Itoa(runner.CPUs)+"\n", "")
	command(t, t.TempDir(), []string{"cpus", "extra"}, 2, "", "models: unknown command \"extra\" for \"models cpus\"\n")
}

func TestRunJobsFlagDefaultsToRunnerBudget(t *testing.T) {
	previous := runner.DefaultJobs
	runner.DefaultJobs = 3
	t.Cleanup(func() { runner.DefaultJobs = previous })

	cmd := newRun(t.TempDir(), new(bytes.Buffer), new(bytes.Buffer))
	got, err := cmd.Flags().GetInt("jobs")
	if err != nil || got != 3 {
		t.Fatalf("default jobs = %d, %v; want 3", got, err)
	}
	if err := cmd.ParseFlags([]string{"--jobs", "2"}); err != nil {
		t.Fatal(err)
	}
	got, err = cmd.Flags().GetInt("jobs")
	if err != nil || got != 2 {
		t.Fatalf("explicit jobs = %d, %v; want 2", got, err)
	}
}

func TestToolsRefusesGroupWritableDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tools")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODELS_TOOLS_DIR", dir)
	command(t, root, []string{"tools"}, 1, "", fmt.Sprintf("models: tools directory %q must be a directory you own and not writable by group or others\n", dir))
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

func TestListingAndToolsCommands(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tool-dir")
	t.Setenv("MODELS_TOOLS_DIR", dir)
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
	const toolsOutput = "QUINT=/example/quint\nQUINT_VERSION=1\nQUINT_HOME=/example/home\nQUINT_EVALUATOR_VERSION=2\n"
	for name, content := range map[string]string{
		manifest.Path:     catalog,
		"model/README.md": "",
		"model/lock.qnt":  "module lock { invariant mutex = true }\n",
		".github/actions/install-model-tools/install.sh": "printf '%s' '" + toolsOutput + "'",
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
		{[]string{"tools"}, toolsOutput},
	} {
		t.Run(strings.Join(row.args, " "), func(t *testing.T) {
			command(t, root, row.args, 0, row.out, "")
		})
	}
}

// reads prints each model's paths with their roles, sorted by path, as the
// models command reads them; a manifest of no model prints an empty object.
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

func TestUsageErrorsExitTwo(t *testing.T) {
	for _, row := range []struct {
		args []string
		want string
	}{
		{[]string{}, "command"}, {[]string{"misspelled"}, "misspelled"}, {[]string{"validate", "extra"}, "extra"}, {[]string{"list", "--unknown"}, "--unknown"},
		{[]string{"--x=1", "validate"}, "--x"}, {[]string{"reads", "extra"}, "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if code := execute(t.TempDir(), row.args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.want) {
			t.Errorf("%v = (%d, %q, %q), want usage error naming %s", row.args, code, stdout.String(), stderr.String(), row.want)
		}
	}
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
		manifest.ToolRows: "",
		"model/README.md": "",
		"model/lock.qnt":  "module lock { invariant mutex = true }\n",
		".github/actions/install-model-tools/install.sh": "printf '%s\\n' QUINT=/example/quint QUINT_VERSION=1 QUINT_HOME=/example/home QUINT_EVALUATOR_VERSION=2\n",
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

func TestRunRequiresModelsOrAll(t *testing.T) {
	root := runRepo(t, `{"schema":1,"models":[]}`)
	command(t, root, []string{"run", "--depth", "ci"}, 2, "", "run: name one or more models or use --all\n")
}

// Manifest validation refuses a Go test whose module is under a symbolic
// link, so select and run exit 2, naming the module and the link, before
// they select anything. The same module named where it lies selects.
func TestSelectAndRunRefuseAGoTestModuleUnderALink(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"properties":[{"name":"mutex","kind":"hold"}]`,
		`"properties":[{"name":"mutex","kind":"hold"},{"name":"agrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"{module}","package":"checks","run":"^TestReplay$"}]`, 1)
	for _, module := range []string{"pk/mod", "real/mod"} {
		t.Run(module, func(t *testing.T) {
			root := runRepo(t, strings.Replace(catalog, "{module}", module, 1))
			for name, content := range map[string]string{"real/mod/go.mod": "module example.com/mod\ngo 1.23\n", "real/mod/checks/check_test.go": "package checks\n"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("real", filepath.Join(root, "pk")); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"select", "--depth", "ci"}, {"run", "lock", "--depth", "ci", "--stage", "go-tests"}} {
				var stdout, stderr bytes.Buffer
				code := execute(root, args, &stdout, &stderr)
				if module == "real/mod" {
					if args[0] == "select" && (code != 0 || !strings.Contains(stdout.String(), `"id":"lock"`)) {
						t.Errorf("%v under no link = (%d, %q, %q), want the matrix", args, code, stdout.String(), stderr.String())
					}
					continue
				}
				if want := "go_tests[0].module: Go module pk/mod is under the symbolic link pk"; code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), want) {
					t.Errorf("%v = (%d, %q, %q), want exit 2 naming %q", args, code, stdout.String(), stderr.String(), want)
				}
			}
		})
	}
}

func TestRunAllOnEmptyManifest(t *testing.T) {
	root := runRepo(t, `{"schema":1,"models":[]}`)
	command(t, root, []string{"run", "--all", "--depth", "ci"}, 0, "## Formal models\n\nNo models selected.\n", "")
}

func TestCancellationDuringManifestLoad(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"faults":[]`, `"faults":[{"name":"break-mutex","patch":"model/fault.patch","violates":"mutex"}]`, 1)
	for _, name := range []string{"run", "validate", "list", "select", "job"} {
		t.Run(name, func(t *testing.T) {
			root := runRepo(t, catalog)
			patch := "--- a/model/lock.qnt\n+++ b/model/lock.qnt\n@@ -1 +1 @@\n"
			if err := os.WriteFile(filepath.Join(root, "model/fault.patch"), []byte(patch), 0o600); err != nil {
				t.Fatal(err)
			}
			interruptGit(t, "apply")
			args := []string{name}
			if name == "run" {
				assertInterruptedRun(t, root, append(args, "lock", "--depth", "ci"))
				return
			}
			switch name {
			case "select":
				args = append(args, "--depth", "ci", "--all")
			case "job":
				args = append(args, "lock", "--depth", "ci", "--stage", "exhaustive", "--image", "example-image")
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

func TestCancellationDuringChangedSince(t *testing.T) {
	root := runRepo(t, lockCatalog)
	interruptGit(t, "rev-parse")
	assertInterruptedRun(t, root, []string{"run", "--all", "--depth", "ci", "--changed-since", "base"})
}

func TestCancelledRunPrintsReportAndSummaryWriteErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := filepath.Join(t.TempDir(), "missing")
	reportPath, summaryPath := filepath.Join(dir, "report.jsonl"), filepath.Join(dir, "summary.md")
	var stdout, stderr bytes.Buffer
	args := []string{"run", "lock", "--depth", "ci", "--report", reportPath, "--summary", summaryPath}
	code := executeContext(ctx, "", args, &stdout, &stderr)
	want := fmt.Sprintf("models: open %s: %v\nopen %s: %v\nmodels: interrupted\n", reportPath, syscall.ENOENT, summaryPath, syscall.ENOENT)
	if code != 1 || stderr.String() != want {
		t.Fatalf("exit = %d, stderr = %q, want exit 1 and %q", code, stderr.String(), want)
	}
}

func TestCancelledRunAllWithoutManifestWritesNoModelRows(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	reportPath, summaryPath := filepath.Join(dir, "report.jsonl"), filepath.Join(dir, "summary.md")
	var stdout, stderr bytes.Buffer
	args := []string{"run", "--all", "--depth", "ci", "--report", reportPath, "--summary", summaryPath}
	code := executeContext(ctx, "", args, &stdout, &stderr)
	const want = "## Formal models\n\nRun interrupted.\n"
	if code != 1 || stderr.String() != "models: interrupted\n" || stdout.String() != want {
		t.Fatalf("%v = (%d, %q, %q)", args, code, stdout.String(), stderr.String())
	}
	if data, err := os.ReadFile(reportPath); err != nil || len(data) != 0 {
		t.Fatalf("report = %q (%v), want empty file", data, err)
	}
	if data, err := os.ReadFile(summaryPath); err != nil || string(data) != want {
		t.Fatalf("summary = %q (%v), want %q", data, err, want)
	}
}

// The stand-in signals only after the expected Git call starts, then waits for cancellation.
func interruptGit(t *testing.T, operation string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = " + operation + " ] || exit 9\nkill -USR1 \"$PPID\"\nexec /bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func assertInterruptedRun(t *testing.T, root string, args []string) {
	t.Helper()
	dir := t.TempDir()
	reportPath, summaryPath := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "summary.md")
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGUSR1)
	defer stop()
	var stdout, stderr bytes.Buffer
	code := executeContext(ctx, root, append(args, "--report", reportPath, "--summary", summaryPath), &stdout, &stderr)
	const row = "NORESULT lock selection: interrupted"
	if code != 1 || stderr.String() != "models: interrupted\n" || !strings.Contains(stdout.String(), row) {
		t.Fatalf("%v = (%d, %q, %q)", args, code, stdout.String(), stderr.String())
	}
	report, err := os.ReadFile(reportPath)
	if err != nil || !bytes.Contains(report, []byte(row)) {
		t.Fatalf("report = %s (%v)", report, err)
	}
	summary, err := os.ReadFile(summaryPath)
	if err != nil || !bytes.Contains(summary, []byte("- `lock` (selection): **NORESULT** — interrupted")) || !bytes.HasSuffix(stdout.Bytes(), summary) {
		t.Fatalf("summary = %s (%v)", summary, err)
	}
}

func TestCancellationTakesPrecedenceOverUsage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, name := range []string{"run", "validate", "list", "tools", "select", "job"} {
		var stdout, stderr bytes.Buffer
		args := []string{name, "--unknown"}
		code := executeContext(ctx, t.TempDir(), args, &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || stderr.String() != "models: interrupted\n" {
			t.Errorf("%v = (%d, %q, %q)", args, code, stdout.String(), stderr.String())
		}
	}
	// Valid syntax also reaches the per-command flag checks.
	for _, args := range [][]string{{"select"}, {"job", "lock"}} {
		var stdout, stderr bytes.Buffer
		code := executeContext(ctx, t.TempDir(), args, &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || stderr.String() != "models: interrupted\n" {
			t.Errorf("%v = (%d, %q, %q)", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestRunRejectsGroupWritableQuintTools(t *testing.T) {
	root := runRepo(t, lockCatalog)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODELS_TOOLS_DIR", dir)
	detail := fmt.Sprintf("tools directory %q must be a directory you own and not writable by group or others", dir)
	want := "NORESULT lock tools: " + detail + " [backend=ci-tools manifest; bounds=none; seed=none; completed=no]\n" +
		"## Formal models\n\n- `lock` (tools): **NORESULT** — " + detail + "\n- `lock` / `mutex`: not decided by this run.\n"
	command(t, root, []string{"run", "lock", "--depth", "ci", "--stage", "typecheck"}, 1, want, "")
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
	path := filepath.Join(cmd.Dir, ".github/scripts/ci-tools.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("ci_tools_field() { echo 0.62.4; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), helper+"=1", "MODELS_TOOLS_DIR="+t.TempDir(), "MODELS_JAVA=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	wantJob := "go -C tools run ./models/cmd/models job lock --depth ci --stage exhaustive --image "
	if err := cmd.Run(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 || unstamped(&stderr) != "" {
		t.Fatalf("process = %v, %v; stdout %q, stderr %q", cmd.ProcessState, err, &stdout, &stderr)
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(line, "NOTRUN lock mutex exhaustive:") {
			if !strings.Contains(line, wantJob) || !strings.Contains(line, "| kubectl -n <the build namespace> create -f -") ||
				!strings.Contains(line, `"Build Jobs" in tests/models/README.md`) || !strings.HasSuffix(line, "completed=no]") || strings.Contains(line, "; time=") {
				t.Fatal(line)
			}
			return
		}
	}
	t.Fatal(stdout.String())
}

func TestRunEnforceLimit(t *testing.T) {
	root := runRepo(t, strings.Replace(lockCatalog, `"limit":"1m"`, `"limit":"50ms"`, 1))
	dir := t.TempDir()
	t.Setenv("MODELS_TOOLS_DIR", dir)
	const install = `printf 'QUINT=%s/quint\nQUINT_VERSION=1\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=2\n' "$1" "$1"`
	if err := os.WriteFile(filepath.Join(root, ".github/actions/install-model-tools/install.sh"), []byte(install), 0o600); err != nil {
		t.Fatal(err)
	}
	const quint = "#!/bin/sh\nsleep 0.2\nprintf '[ok] No violation found (200ms).\\nChecked invariants: mutex\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "quint"), []byte(quint), 0o700); err != nil {
		t.Fatal(err)
	}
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
	if err := os.WriteFile(filepath.Join(root, ".github/actions/install-model-tools/install.sh"), []byte("exit 29\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODELS_TOOLS_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	args := []string{"run", "lock", "--depth", "deep", "--stage", "simulate", "--run-number=-1"}
	if code := execute(root, args, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "NORESULT lock tools:") ||
		strings.Contains(stdout.String(), "family approved") || stderr.Len() != 0 {
		t.Fatalf("%v = (%d, %q, %q)", args, code, &stdout, &stderr)
	}
}

func TestChangedSinceSelectsFamilyInputs(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"inputs":[]`, `"inputs":[{"family":"approved","path":"shards/sub/approved_{shard}.qnt","shards":16,
		"depth":"deep","use":"tlc-main","timeout":"75m","generate":["generate","data/source.txt","data/{shard}.json","unrelated.txt"]},
		{"family":"nested","path":"tests/models/shards/{shard}.qnt","shards":16,"depth":"deep","use":"tlc-main","timeout":"75m"},
		{"family":"root","path":"approved_{shard}.qnt","shards":16,"depth":"deep","use":"tlc-main","timeout":"75m"}]`, 1)
	root := runRepo(t, catalog)
	if err := os.Mkdir(filepath.Join(root, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"generate", "data/source.txt", "data/3.json", "data/16.json"} {
		if err := os.WriteFile(filepath.Join(root, path), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	models := []selection.Model{{Model: m.Models()[0]}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"shards/sub/approved_3.qnt", 1},
		{"shards/sub/other.qnt", 0},
		{"approved_3.qnt", 1},
		{"approved_16.qnt", 0},
		{"generate", 1},
		{"data/source.txt", 1},
		{"data/3.json", 1},
		{"data/16.json", 0},
		{"shards/elsewhere.qnt", 0},
		{"tests/models/other/x.qnt", 0},
		{"unrelated.txt", 0},
	} {
		if got := selection.Changed(t.Context(), root, models, []string{tc.path}, nil, &bytes.Buffer{}); len(got) != tc.want {
			t.Errorf("change to %s selected %v, want %d model(s)", tc.path, got, tc.want)
		}
	}
}

// A path the manifest names may be a symlink within the repository, which validation and the scratch
// copy follow, so a change to its target selects the model as a change to the link does. A chain of
// links selects on every link it passes through: retargeting the middle one changes what the copy
// reads. A `..` after a link leaves the link's target, as the kernel and the copy walk it, not the
// directory that holds the link.
func TestChangedSinceSelectsTheTargetOfASymlinkedPath(t *testing.T) {
	catalog := strings.Replace(lockCatalog, `"inputs":[]`, `"inputs":[{"path":"inputs/data","depth":"ci","use":"go-test-data"},
		{"path":"inputs/chain","depth":"ci","use":"go-test-data"},
		{"path":"inputs/dotted","depth":"ci","use":"go-test-data"},
		{"path":"linked/file.txt","depth":"ci","use":"go-test-data"}]`, 1)
	root := runRepo(t, catalog)
	for _, dir := range []string{"inputs", "shared/data", "shared/v1", "shared/v2/sub"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"shared/file.txt", "shared/v2/data.txt"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"inputs/data": "../shared/data", "linked": "shared",
		"inputs/chain": "../shared/current", "shared/current": "v1",
		"inputs/dotted": "../shared/latest/../data.txt", "shared/latest": "v2/sub",
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	models := []selection.Model{{Model: m.Models()[0]}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"inputs/data", 1},
		{"linked", 1},
		{"shared/data/new.txt", 1},
		{"shared/file.txt", 1},
		{"shared/other.txt", 0},
		{"inputs/chain", 1},
		{"shared/current", 1}, // The middle link: retargeting it reads another directory.
		{"shared/v1/new.txt", 1},
		{"shared/v2/new.txt", 0},
		{"inputs/dotted", 1},
		{"shared/latest", 1}, // Retargeting it moves what `..` leaves.
		{"shared/v2/data.txt", 1},
		{"shared/data.txt", 0}, // Where `..` would lead if it were applied before the link.
	} {
		if got := selection.Changed(t.Context(), root, models, []string{tc.path}, nil, &bytes.Buffer{}); len(got) != tc.want {
			t.Errorf("change to %s selected %v, want %d model(s)", tc.path, got, tc.want)
		}
	}
}

// A symlink inside a directory the manifest names is followed by the scratch copy, through linked
// directories too, so a change to its target selects the model. A link that forms a cycle ends the walk.
func TestChangedSinceSelectsTheTargetOfASymlinkInsideANamedDirectory(t *testing.T) {
	root := runRepo(t, lockCatalog)
	for _, path := range []string{"shared/data.txt", "lib/README.md", "deep/file.txt", ".git/linked/x"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"model/data.txt": "../shared/data.txt", "model/lib": "../lib", "lib/more.txt": "../deep/file.txt", "model/loop": ".",
		"model/.git": "../.git", // The copy leaves out .git, so nothing under it selects the model.
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	models := []selection.Model{{Model: m.Models()[0]}}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"model/lock.qnt", 1},
		{"shared/data.txt", 1},
		{"lib/README.md", 1},
		{"deep/file.txt", 1},
		{"shared/other.txt", 0},
		{"deep/other.txt", 0},
		{".git/linked/x", 0},
	} {
		if got := selection.Changed(t.Context(), root, models, []string{tc.path}, nil, &bytes.Buffer{}); len(got) != tc.want {
			t.Errorf("change to %s selected %v, want %d model(s)", tc.path, got, tc.want)
		}
	}
}
