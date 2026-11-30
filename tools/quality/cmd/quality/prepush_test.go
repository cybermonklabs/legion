package main

import (
	"strings"
	"testing"
)

// A command line the prepush command cannot read exits 2 and runs nothing.
func TestPrepushUsageErrorsExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{"prepush", "extra"},
		{"prepush", "--jobs", "-1"},
		{"prepush", "--no-such-flag"},
	} {
		code, stdout, stderr := runQuality(t, args...)
		if code != 2 {
			t.Errorf("quality %s exited %d, want 2; stdout %q stderr %q", strings.Join(args, " "), code, stdout, stderr)
		}
		if strings.Contains(stdout, "prepush:") {
			t.Errorf("quality %s ran: %s", strings.Join(args, " "), stdout)
		}
	}
}

// The command names its flags in its help.
func TestPrepushHelpNamesItsFlags(t *testing.T) {
	code, stdout, _ := runQuality(t, "prepush", "--help")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, flag := range []string{"--target", "--jobs", "--out"} {
		if !strings.Contains(stdout, flag) {
			t.Errorf("the help names no %s:\n%s", flag, stdout)
		}
	}
}
