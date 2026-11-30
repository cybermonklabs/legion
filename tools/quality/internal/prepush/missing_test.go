package prepush

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// A tool no pin supplies and this machine lacks answers as itself: it names itself in the step's
// incomplete file and the run's, and exits 127.
func TestMissingToolNamesItselfIncomplete(t *testing.T) {
	dir := t.TempDir()
	step, runFile := filepath.Join(dir, "step"), filepath.Join(dir, "run")
	t.Setenv(run.IncompleteFile, step)
	t.Setenv(run.RunIncompleteFile, runFile)
	t.Setenv("GITHUB_JOB", "test")
	var stderr bytes.Buffer
	if code := MissingMain("tmux", []string{"-V"}, &stderr); code != 127 {
		t.Fatalf("exit %d, want 127", code)
	}
	for _, f := range []string{step, runFile} {
		got, err := os.ReadFile(f)
		if err != nil || !strings.Contains(string(got), "tmux is not on this machine") {
			t.Fatalf("%s holds %q, %v", f, got, err)
		}
	}
	got, _ := os.ReadFile(runFile)
	if !strings.HasPrefix(string(got), "test\t") {
		t.Fatalf("the run's file %q names no job", got)
	}
}

// A tool missing inside a harness the job started fails the harness; the job's failed steps are
// then incomplete, since the failure may be the machine's, never passed or failed.
func TestMissingToolInAHarnessLeavesItsJobIncomplete(t *testing.T) {
	job := routerWorkflow + `  test:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Start a harness
        run: (printf 'test\tyq is not on this machine\n' >> "$QUALITY_PREPUSH_RUN_INCOMPLETE"; echo 1 > "$RUNNER_TEMP/status") &
      # prepush: completion
      - name: Judge the harness
        run: |
          for _ in $(seq 1 50); do [ -f "$RUNNER_TEMP/status" ] && break; sleep 0.1; done
          exit "$(cat "$RUNNER_TEMP/status")"
  other:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Fails on its own
        run: exit 1
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": job})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, _ *run.Contexts) {
		o.RunIncomplete = filepath.Join(t.TempDir(), "run-incomplete")
	})
	if r := result(t, res, "Judge the harness"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "yq is not on this machine") {
		t.Fatalf("the judge is %+v, want incomplete naming yq", r)
	}
	if r := result(t, res, "Fails on its own"); r.Status != run.StepFailed {
		t.Fatalf("another job's failure is %+v, want failed", r)
	}
}
