package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pkg = "example.com/model"

func events(test, action string) string {
	var b strings.Builder
	for _, event := range []string{
		`{"Action":"start","Package":"%[1]s"}`,
		`{"Action":"run","Package":"%[1]s","Test":"%[2]s"}`,
		`{"Action":"output","Package":"%[1]s","Test":"%[2]s","Output":"--- %[4]s: %[2]s (0.00s)\n","OutputType":"frame"}`,
		`{"Action":"%[3]s","Package":"%[1]s","Test":"%[2]s"}`,
		`{"Action":"%[3]s","Package":"%[1]s"}`,
	} {
		fmt.Fprintf(&b, event+"\n", pkg, test, action, strings.ToUpper(action))
	}
	return b.String()
}

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheBaselineMustPassAndEachFaultMustFailItsSelectedTest(t *testing.T) {
	dir := t.TempDir()
	test2json := script(t, dir, "test2json", "shift 3\nexec \"$@\"\n")
	passes := script(t, dir, "passes", "cat <<'EOF'\n"+events("TestAgrees", "pass")+"EOF\n")
	fails := script(t, dir, "fails", "cat <<'EOF'\n"+events("TestAgrees", "fail")+"EOF\nexit 1\n")
	otherFails := script(t, dir, "other", "cat <<'EOF'\n"+events("TestOther", "fail")+"EOF\nexit 1\n")
	crashes := script(t, dir, "crashes", "echo 'fatal: cannot start' >&2\nexit 1\n")
	for _, tc := range []struct {
		name, baseline string
		faults         []string
		want           int
		says           string
	}{
		{"caught", passes, []string{fails}, 0, "is caught: Go tests failed: TestAgrees"},
		{"a fault binary that passes", passes, []string{fails, passes}, 1, passes + " is not caught by ^TestAgrees$: FAIL fault escaped"},
		{"a baseline that fails", fails, []string{fails}, 1, "the baseline " + fails + " does not pass ^TestAgrees$"},
		{"a missing fault binary", passes, []string{filepath.Join(dir, "missing")}, 1, filepath.Join(dir, "missing") + " is not caught by ^TestAgrees$: NORESULT"},
		{"a fault binary that does not start its tests", passes, []string{crashes}, 1, crashes + " is not caught by ^TestAgrees$: NORESULT"},
		{"a failure of another test", passes, []string{otherFails}, 1, otherFails + " is not caught by ^TestAgrees$: NORESULT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := append([]string{"--test2json", test2json, "--import-path", pkg, "--run", "^TestAgrees$", "--baseline", tc.baseline}, tc.faults...)
			if got := run(t.Context(), args, &stdout, &stderr); got != tc.want || !strings.Contains(stdout.String()+stderr.String(), tc.says) {
				t.Errorf("exit %d, want %d; output:\n%s%s\nwant it to say %q", got, tc.want, stdout.String(), stderr.String(), tc.says)
			}
		})
	}
}

func TestARunPatternThatNamesNoTestIsAUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := run(t.Context(), []string{"--test2json", "t", "--import-path", pkg, "--run", "Agrees", "--baseline", "b", "f"}, &stdout, &stderr); got != 2 {
		t.Errorf("exit %d, want 2: %s", got, stderr.String())
	}
}
