package testexec

import (
	"os"
	"slices"
	"strings"
)

// harnessEnv names the variables through which Bazel's test runner, and the test main rules_go
// generates for a go_test, make a process the target's own test run rather than a plain run of
// its binary: which tests it runs (TEST_TOTAL_SHARDS, TEST_SHARD_INDEX, TESTBRIDGE_TEST_ONLY,
// TESTBRIDGE_TEST_RUNNER_FAIL_FAST) and which of the run's files it writes (TEST_SHARD_STATUS_FILE,
// XML_OUTPUT_FILE, which with GO_TEST_WRAP and GO_TEST_WRAP_TESTV has it write the target's
// test.xml, and COVERAGE_OUTPUT_FILE). rules_go reads each in go/tools/builders
// generate_test_main.go and go/tools/bzltestutil wrap.go.
var harnessEnv = []string{
	"TEST_TOTAL_SHARDS",
	"TEST_SHARD_INDEX",
	"TEST_SHARD_STATUS_FILE",
	"TESTBRIDGE_TEST_ONLY",
	"TESTBRIDGE_TEST_RUNNER_FAIL_FAST",
	"XML_OUTPUT_FILE",
	"GO_TEST_WRAP",
	"GO_TEST_WRAP_TESTV",
	"COVERAGE_OUTPUT_FILE",
}

// SelfEnv is the environment of a child process that runs the test binary itself again
// (os.Args[0], or os.Executable in the test's process): env, usually os.Environ(), without the
// variables Bazel's test runner gives the target's own run (harnessEnv), then extra. A child that
// inherited them would act as one more run of the target: under shard_count it would run only its
// shard's tests, so a child started to run one named test of the other shard runs none, and it
// would write the shard status file and the target's test.xml. Paths and bounds the child shares
// with its test (TEST_TMPDIR, TEST_SRCDIR, the runfiles, TEST_TIMEOUT) stay.
func SelfEnv(env []string, extra ...string) []string {
	kept := make([]string, 0, len(env)+len(extra))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(harnessEnv, name) {
			kept = append(kept, entry)
		}
	}
	return append(kept, extra...)
}

// SelfUnset is a line of shell that unsets each variable SelfEnv drops, newline included. A
// stand-in script that code under test starts with the test's own environment, and that runs the
// test binary itself, runs it before it starts the binary, as SelfEnv's caller sets a child's Env.
func SelfUnset() string {
	return "unset " + strings.Join(harnessEnv, " ") + "\n"
}

// UnsetRunnerEnv takes each variable SelfEnv drops out of this process's own environment. A
// package whose code under test starts the test binary itself with the process's environment (a
// launcher that merges a child's environment over os.Environ()) calls it in TestMain, before
// m.Run: the test main rules_go generates has read every one of them before it calls TestMain
// (testsInShard, the filter and the report flags), so the run keeps its shard and its report while
// each child the code starts gets none of them.
func UnsetRunnerEnv() error {
	for _, name := range harnessEnv {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	return nil
}
