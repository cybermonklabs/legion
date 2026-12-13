package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefillCLIRestrictsTheRestoreControlFlagEvenWhenEmpty(t *testing.T) {
	t.Parallel()
	script := filepath.Join("..", "..", "..", "..", "scripts", "e2e-refill.sh")
	for _, row := range []struct {
		name, scenario string
		control        []string
		want           string
	}{
		{"resume empty", "resume", []string{"--restore-control", ""}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"all empty", "all", []string{"--restore-control", ""}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"role-markers empty", "role-markers", []string{"--restore-control", ""}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"resume named", "resume", []string{"--restore-control", "keep-old-process"}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"restore empty", "restore-restart", []string{"--restore-control", ""}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"restore unknown", "restore-restart", []string{"--restore-control", "unknown"}, "--restore-control keep-old-process requires --scenario restore-restart"},
		{"restore named reaches binary validation", "restore-restart", []string{"--restore-control", "keep-old-process"}, "not an executable:"},
		{"resume without control reaches binary validation", "resume", nil, "not an executable:"},
		{"all without control reaches binary validation", "all", nil, "not an executable:"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := []string{script, "--scenario", row.scenario, "--listener-bin", filepath.Join(t.TempDir(), "absent-listener")}
			args = append(args, row.control...)
			output, err := exec.CommandContext(t.Context(), "bash", args...).CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(string(output), row.want) {
				t.Fatalf("CLI output=%q error=%v, want exit 2 naming %q", output, err, row.want)
			}
		})
	}
}
