package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func command(t *testing.T, root string, args []string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(root, args, &stdout, &stderr)
	if code != wantCode || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Fatalf("%v = (%d, %q, %q), want (%d, %q, %q)", args, code, stdout.String(), stderr.String(), wantCode, wantOut, wantErr)
	}
}

func TestMissingGitIsAPrerequisiteError(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", root)
	command(t, root, []string{"validate"}, 1, "", "models: missing prerequisite: git is not on PATH\n")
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

func TestReadsReportsWrongModelShapeAsManifestError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, manifest.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema": 1, "models": [{"id":"fixture", "dir":"tests/models/fixture", "code":true}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	command(t, root, []string{"reads"}, 2, "", "manifest: models[0] (fixture): expected an array of code paths\n")
}

func TestUsageErrorsExitTwo(t *testing.T) {
	for _, row := range []struct {
		args []string
		want string
	}{
		{[]string{}, "command"}, {[]string{"misspelled"}, "misspelled"}, {[]string{"validate", "extra"}, "extra"}, {[]string{"list", "--unknown"}, "--unknown"},
		{[]string{"--x=1", "validate"}, "--x"},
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

func TestRunAllOnEmptyManifest(t *testing.T) {
	root := runRepo(t, `{"schema":1,"models":[]}`)
	command(t, root, []string{"run", "--all", "--depth", "ci"}, 0, "## Formal models\n\nNo models selected.\n", "")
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
		os.Args = []string{"models", "run", "lock", "--depth", "ci", "--stage", "simulate"}
		main()
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunExitBecomesProcessStatus$")
	cmd.Dir = runRepo(t, lockCatalog)
	cmd.Env = append(os.Environ(), helper+"=1", "MODELS_TOOLS_DIR="+t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 || !strings.Contains(stdout.String(), "NOTRUN lock mutex simulate: search stage is not available") || stderr.Len() != 0 {
		t.Fatalf("process = %v, %v; stdout %q, stderr %q", cmd.ProcessState, err, &stdout, &stderr)
	}
}
