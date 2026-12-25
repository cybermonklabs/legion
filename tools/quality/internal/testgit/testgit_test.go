package testgit

import (
	"os"
	"strings"
	"testing"
)

func TestGuardKeepsTheDeadlinesOfTheRunAndClearsTheOtherGuardedVariables(t *testing.T) {
	// Guard also unsets inherited guarded variables and sets the git fences, which t.Setenv does
	// not restore.
	environ := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range environ {
			key, value, _ := strings.Cut(entry, "=")
			if err := os.Setenv(key, value); err != nil {
				t.Errorf("restore %s: %v", key, err)
			}
		}
	})
	kept := map[string]string{
		"LEGION_DEADLINE_END":       "1766246400",
		"LEGION_ACTION_DEADLINE_MS": "1766246401000",
		"GITHUB_ACTIONS":            "true",
		"LEGION_TEST_PG_DSN":        "postgres://example.invalid/test",
		"LEGION_E2E_ROOT":           "/example",
	}
	cleared := []string{
		"LEGION_DEADLINE_ENDS",
		"LEGION_ACTION_DEADLINE_MS_LEFT",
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
}
