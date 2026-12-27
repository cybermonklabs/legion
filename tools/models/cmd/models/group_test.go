package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestRunConcurrentCLI(t *testing.T) {
	second := strings.Replace(strings.TrimSuffix(strings.TrimPrefix(lockCatalog, `{"schema":1,"models":[`), `]}`), `"id":"lock"`, `"id":"second"`, 1)
	catalog := strings.TrimSuffix(lockCatalog, `]}`) + "," + second + `]}`
	root := runRepo(t, catalog)
	fakeQuint(t, "#!/bin/sh\nprintf '[ok] No violation found (1ms).\\nChecked invariants: mutex\\n'\n")
	var stdout, stderr bytes.Buffer
	args := []string{"run", "lock", "second", "--depth", "ci", "--stage", "simulate", "--concurrent", "--jobs", "2"}
	if status := execute(root, args, &stdout, &stderr); status != 0 {
		t.Fatalf("status=%d stdout=%s stderr=%s", status, &stdout, &stderr)
	}
	for _, id := range []string{"lock", "second"} {
		if !strings.Contains(stdout.String(), "PASS "+id+" mutex simulate:") {
			t.Errorf("missing selected model %s:\n%s", id, &stdout)
		}
	}
	stdout.Reset()
	stderr.Reset()
	args[len(args)-1] = "0"
	if status := execute(root, args, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
		t.Fatalf("invalid jobs: status=%d stdout=%s stderr=%s", status, &stdout, &stderr)
	}
}

func TestMatrixGroupLauncher(t *testing.T) {
	if os.Getenv("MODELS_TEST_GROUP_MAIN") == "1" {
		os.Args = append([]string{"models"}, os.Args[slices.Index(os.Args, "--")+1:]...)
		main()
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, source, _, _ := runtime.Caller(0)
	launcher := filepath.Join(filepath.Dir(source), "../../../../tests/models/matrix-leg.sh")
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		launcher = filepath.Join(root, "_main/tests/models/matrix-leg.sh")
	}
	wrapper := filepath.Join(t.TempDir(), "models")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+strconv.Quote(exe)+" -test.run='^TestMatrixGroupLauncher$' -- \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODELS_TEST_GROUP_MAIN", "1")
	t.Setenv("LEGION_TEST_PG_DSN", "must-not-reach-non-postgres-check")
	t.Setenv("DISPATCH_TEST_DATABASE_URL", "must-not-reach-non-postgres-check")
	t.Setenv("MODELS_JOB_LIMIT", "1")
	fakeQuint(t, "#!/bin/sh\n[ -z \"$LEGION_TEST_PG_DSN$DISPATCH_TEST_DATABASE_URL\" ] || exit 98\n[ \"$MODELS_JAVA\" = 0 ] || exit 97\nprintf '[ok] No violation found (1ms).\\nChecked invariants: mutex\\n'\n")
	second := strings.Replace(strings.TrimSuffix(strings.TrimPrefix(lockCatalog, `{"schema":1,"models":[`), `]}`), `"id":"lock"`, `"id":"second"`, 1)
	catalog := strings.TrimSuffix(lockCatalog, `]}`) + "," + second + `]}`
	for _, tc := range []struct {
		name   string
		change func(string) string
		tail   []string
		status int
	}{
		{"selected group", func(s string) string { return s }, []string{"--", "--stage", "simulate", "--property", "mutex"}, 0},
		{"unknown child", func(s string) string { return s }, []string{"unknown"}, 2},
		{"configured workers exceed group", func(s string) string {
			return strings.ReplaceAll(s, `"steps":1}},`, `"steps":1},"exhaustive":{"workers":4,"heap":"1G"}},`)
		}, nil, 2},
		{"group deadline", func(s string) string {
			return strings.ReplaceAll(s, `"limit":"1m"`, `"limit":"1ns"`)
		}, []string{"--", "--stage", "simulate"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := runRepo(t, tc.change(catalog))
			out := t.TempDir()
			cmd := exec.CommandContext(t.Context(), "bash", append([]string{launcher, "group", wrapper, "ci", "lock", "second"}, tc.tail...)...)
			cmd.Dir, cmd.Env = root, append(os.Environ(), "TEST_UNDECLARED_OUTPUTS_DIR="+out)
			output, err := cmd.CombinedOutput()
			status := 0
			if err != nil {
				if cmd.ProcessState == nil {
					t.Fatal(err)
				}
				status = cmd.ProcessState.ExitCode()
			}
			if status != tc.status {
				t.Fatalf("status=%d want=%d output=%s", status, tc.status, output)
			}
			if tc.status == 2 {
				if _, err := os.Stat(filepath.Join(out, "formal-models.jsonl")); !os.IsNotExist(err) {
					t.Fatalf("usage failure wrote a report: %v", err)
				}
				return
			}
			report, err := os.ReadFile(filepath.Join(out, "formal-models.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			ended := map[string]string{}
			for _, line := range bytes.Split(bytes.TrimSpace(report), []byte("\n")) {
				var event struct{ Package, Test, Action string }
				if err := json.Unmarshal(line, &event); err != nil {
					t.Fatal(err)
				}
				if event.Test == "" && (event.Action == "pass" || event.Action == "fail") {
					ended[event.Package] = event.Action
				}
			}
			want := "pass"
			if tc.status != 0 {
				want = "fail"
			}
			if ended["models:lock"] != want || ended["models:second"] != want {
				t.Fatalf("model terminal events=%v, output=%s", ended, output)
			}
			if _, err := os.Stat(filepath.Join(out, "formal-models-summary.md")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
