package testgit

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testwait"
)

func TestGuardKeepsTheRunsDeadlineAndClearsTheOtherGuardedVariables(t *testing.T) {
	saved := map[string]*string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if guarded(key) {
			saved[key] = &value
		}
	}
	for _, entry := range fences {
		key, _, _ := strings.Cut(entry, "=")
		if value, set := os.LookupEnv(key); set {
			saved[key] = &value
		} else {
			saved[key] = nil
		}
	}
	t.Cleanup(func() {
		for key, value := range saved {
			var err error
			if value == nil {
				err = os.Unsetenv(key)
			} else {
				err = os.Setenv(key, *value)
			}
			if err != nil {
				t.Errorf("restore %s: %v", key, err)
			}
		}
	})
	kept := map[string]string{
		"LEGION_DEADLINE_END":    "1766246400",
		"LEGION_DEADLINE_BUDGET": "55",
		"GITHUB_ACTIONS":         "true",
		"LEGION_TEST_PG_DSN":     "postgres://example.invalid/test",
		"LEGION_E2E_ROOT":        "/example",
	}
	cleared := []string{
		"LEGION_DEADLINE_ENDS",
		"LEGION_DEADLINE_BUDGETS",
		"LEGION_ACTION_DEADLINE_MS",
		"LEGION_BASE_SHA",
		"GIT_DIR",
		"JJ_CONFIG",
		"GH_TOKEN",
		"GITHUB_TOKEN",
		"PUBLIC_LEAK_CHECK_ROOT",
		"SSH_AUTH_SOCK",
		"OMP_SESSION_SQL_DSN_FILE",
	}
	for key, value := range kept {
		t.Setenv(key, value)
	}
	for _, key := range cleared {
		t.Setenv(key, "guarded")
	}
	if err := Guard(); err != nil {
		t.Fatal(err)
	}
	for key, want := range kept {
		if got, set := os.LookupEnv(key); !set || got != want {
			t.Errorf("after Guard, %s is %q (set %t); want %q kept", key, got, set, want)
		}
	}
	for _, key := range cleared {
		if got, set := os.LookupEnv(key); set {
			t.Errorf("after Guard, %s is %q; want it cleared", key, got)
		}
	}
	if got, bounded := testwait.OuterBudget(); !bounded || got != 55*time.Second {
		t.Errorf("after Guard, testwait.OuterBudget() = %s, %t; want the 55 s of LEGION_DEADLINE_BUDGET, true: LEGION_DEADLINE_END is set, so OuterBudget reads the budget that bazel/sh/deadline.sh exports", got, bounded)
	}
}
