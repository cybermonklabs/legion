package testexec

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// SelfEnv drops each variable of Bazel's test runner and keeps every other, a name that only
// begins like one of them among them, and appends the caller's own after them in order.
func TestSelfEnvDropsTheTestRunnersVariablesAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	env := []string{
		"PATH=/bin",
		"TEST_TMPDIR=/tmp/t",
		"TEST_SHARD_INDEXES=kept",
		"TEST_TIMEOUT=300",
	}
	for _, name := range harnessEnv {
		env = append(env, name+"=from the runner")
	}
	got := SelfEnv(env, "CHILD=1", "PATH=/child/bin")
	want := []string{"PATH=/bin", "TEST_TMPDIR=/tmp/t", "TEST_SHARD_INDEXES=kept", "TEST_TIMEOUT=300", "CHILD=1", "PATH=/child/bin"}
	if !slices.Equal(got, want) {
		t.Fatalf("SelfEnv = %q, want %q", got, want)
	}
}

// A script that runs SelfUnset is left with the environment SelfEnv would give the binary it then
// starts: the shell's env after the line lists every variable but the runner's.
func TestSelfUnsetLeavesAScriptWhatSelfEnvLeaves(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=" + os.Getenv("PATH"), "TEST_TMPDIR=/tmp/t", "TEST_SHARD_INDEXES=kept"}
	for _, name := range harnessEnv {
		env = append(env, name+"=from the runner")
	}
	script := exec.CommandContext(t.Context(), "sh", "-c", SelfUnset()+"env")
	script.Env = env
	output, err := script.Output()
	if err != nil {
		t.Fatalf("the script: %v", err)
	}
	var left []string
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if name, _, _ := strings.Cut(line, "="); slices.Contains(harnessEnv, name) || strings.HasPrefix(name, "TEST_") {
			left = append(left, line)
		}
	}
	slices.Sort(left)
	if want := []string{"TEST_SHARD_INDEXES=kept", "TEST_TMPDIR=/tmp/t"}; !slices.Equal(left, want) {
		t.Fatalf("after SelfUnset the script holds %q of the TEST_ and runner variables, want %q", left, want)
	}
}

// UnsetRunnerEnv leaves this process none of the variables SelfEnv drops, and the rest as they
// stood. Not parallel: it changes the process's environment, which t.Setenv puts back.
func TestUnsetRunnerEnvLeavesTheProcessWhatSelfEnvLeaves(t *testing.T) {
	for _, name := range harnessEnv {
		t.Setenv(name, "from the runner")
	}
	t.Setenv("TEST_SHARD_INDEXES", "kept")
	if err := UnsetRunnerEnv(); err != nil {
		t.Fatalf("UnsetRunnerEnv: %v", err)
	}
	for _, name := range harnessEnv {
		if value, held := os.LookupEnv(name); held {
			t.Errorf("after UnsetRunnerEnv the process holds %s=%s", name, value)
		}
	}
	if got := os.Getenv("TEST_SHARD_INDEXES"); got != "kept" {
		t.Errorf("TEST_SHARD_INDEXES = %q after UnsetRunnerEnv, want it kept", got)
	}
}

const selfChildEnv = "TESTEXEC_SELF_CHILD"

// selfChildRan is the line TestSelfEnvChild prints, in a child a test of SelfEnv starts.
const selfChildRan = "testexec: the child ran the test it names"

// TestSelfEnvChild runs only in the child TestAChildOfTheTestBinaryRunsTheTestItNames starts with
// -test.run naming this test alone, where it prints selfChildRan.
func TestSelfEnvChild(t *testing.T) {
	if os.Getenv(selfChildEnv) == "" {
		t.Skip("runs only as the child of TestAChildOfTheTestBinaryRunsTheTestItNames")
	}
	t.Log(selfChildRan)
}

// A child that runs the test binary again to run one test runs it, whatever shard and filter
// Bazel's runner gave the test that started it: here shard 999 of 1,000, which holds none of this
// package's tests, and a filter that skips the child's test. Under the test main rules_go
// generates, the same child given the runner's variables as they are runs no test, which the
// control asserts wherever it can: where that test main touched the shard status file. Under
// `go test`, whose test main reads none of them, the control cannot fail and says so.
func TestAChildOfTheTestBinaryRunsTheTestItNames(t *testing.T) {
	t.Parallel()
	runner := func(status string) []string {
		return append(os.Environ(),
			"TEST_TOTAL_SHARDS=1000",
			"TEST_SHARD_INDEX=999",
			"TEST_SHARD_STATUS_FILE="+status,
			"TESTBRIDGE_TEST_ONLY=-TestSelfEnvChild",
		)
	}
	run := func(env []string) string {
		t.Helper()
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSelfEnvChild$", "-test.count=1", "-test.v")
		child.Env = append(env, selfChildEnv+"=1")
		output, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("the child: %v\n%s", err, output)
		}
		return string(output)
	}
	touched := func(status string) bool {
		t.Helper()
		_, err := os.Stat(status)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("read the shard status file: %v", err)
		}
		return err == nil
	}

	status := filepath.Join(t.TempDir(), "self-env-status")
	if output := run(SelfEnv(runner(status))); !strings.Contains(output, selfChildRan) {
		t.Errorf("the child given SelfEnv's environment did not run the test it names:\n%s", output)
	}
	if touched(status) {
		t.Errorf("the child given SelfEnv's environment touched the shard status file %s, which is its test's", status)
	}

	control := filepath.Join(t.TempDir(), "runner-env-status")
	output := run(runner(control))
	if !touched(control) {
		t.Logf("control not run: this test binary's main read no shard variable (go test, not rules_go), so a child given them runs its test either way")
		return
	}
	if strings.Contains(output, selfChildRan) {
		t.Errorf("control: the child given the runner's variables as they are still ran the test it names, so the row above proves nothing:\n%s", output)
	}
}
