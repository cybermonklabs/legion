package testdispatchstep

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func standInDispatch(t *testing.T, settings, migrate string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "envoy-dispatch")
	script := "#!/bin/sh\ncase \"$*\" in\nsettings) " + settings + " ;;\nmigrate) " + migrate + " ;;\n*) exit 9 ;;\nesac\n"
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte(script), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func listing(row string) string {
	return fmt.Sprintf(`echo '{"settings":[{"name":"DATABASE_URL","default":null}%s]}'`, row)
}

func TestTheStepOfDispatchRunsUnlessTheBuildMigratesAtItsStart(t *testing.T) {
	t.Parallel()
	const offByDefault = ",{\"name\":\"DISPATCH_MIGRATE_STEP\",\"default\":\"`off`\"}"
	for _, row := range []struct {
		name, settings string
		env            []string
		steps          bool
	}{
		{"the setting has no default", listing(`,{"name":"DISPATCH_MIGRATE_STEP","default":null}`), nil, true},
		{"off by default", listing(offByDefault), nil, false},
		{"off by default, on for this server", listing(offByDefault), []string{"DISPATCH_MIGRATE_STEP=on"}, true},
		{"the setting is not listed", listing(""), nil, false},
		{"no settings command", "exit 2", nil, false},
		{"a test binary that serves under a variable", `[ "$SERVE" = 1 ] || exit 2; ` + listing(`,{"name":"DISPATCH_MIGRATE_STEP","default":null}`), []string{"SERVE=1"}, true},
		{"a build that reads no arguments", `[ -z "$DATABASE_URL" ] || exec sleep 60; exit 2`, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			binary := standInDispatch(t, row.settings, `{ pwd; env; } >"$RAN"`)
			server := exec.Command("/bin/sh", "-c", `exec "$0"`, binary)
			server.Dir = t.TempDir()
			server.Env = append([]string{"RAN=" + ran, "DATABASE_URL=postgres://given", "DISPATCH_LISTEN_FD=3", "GOGC=5", "GODEBUG=gctrace=1"}, row.env...)
			if err := Run(testwait.Context(t), binary, server); err != nil {
				t.Fatal(err)
			}
			wrote, err := os.ReadFile(ran)
			if !row.steps {
				if err == nil {
					t.Fatalf("the step ran:\n%s", wrote)
				}
				return
			}
			if err != nil {
				t.Fatalf("the step did not run: %v", err)
			}
			text := string(wrote)
			if !strings.HasPrefix(text, server.Dir+"\n") || !strings.Contains(text, "\nDATABASE_URL=postgres://given\n") {
				t.Errorf("the step ran with\n%s\nwant the server's directory %s and its environment", text, server.Dir)
			}
			for _, name := range []string{"DISPATCH_LISTEN_FD", "GOGC", "GODEBUG"} {
				if strings.Contains(text, "\n"+name+"=") {
					t.Errorf("the step ran with\n%s\nwant no %s", text, name)
				}
			}
		})
	}
}

func TestADispatchWhoseSettingsCannotBeReadIsAnErrorAndIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, first, want string }{
		{"a signal ends it", "kill -KILL $$", "signal: killed"},
		{"its output is no listing", "echo ready", "invalid character"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			binary := standInDispatch(t, `[ -e "$READ" ] || { : >"$READ"; `+row.first+`; exit 0; }; `+listing(`,{"name":"DISPATCH_MIGRATE_STEP","default":null}`), `: >"$RAN"`)
			server := exec.Command(binary)
			server.Env = []string{"RAN=" + filepath.Join(dir, "ran"), "READ=" + filepath.Join(dir, "read")}
			if err := Run(testwait.Context(t), binary, server); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("Run answers %v, want an error with %q", err, row.want)
			}
			if err := Run(testwait.Context(t), binary, server); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "ran")); err != nil {
				t.Errorf("once the settings can be read, the step did not run: %v", err)
			}
		})
	}
}

func TestSettingsWithNoEnvironmentReadsThisProcesssWithoutItsDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://given")
	t.Setenv("SERVE", "1")
	binary := standInDispatch(t, `[ -z "$DATABASE_URL" ] && [ "$SERVE" = 1 ] || exit 2; `+listing(""), "exit 9")
	defaults, err := Settings(testwait.Context(t), binary, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, listed := defaults["DATABASE_URL"]; !listed {
		t.Errorf("Settings with a nil environment answers %v, want the listing that a process with SERVE and no DATABASE_URL prints", defaults)
	}
}

func TestADispatchThatDoesNotStartIsAnErrorAndIsReadAgain(t *testing.T) {
	t.Parallel()
	binary := standInDispatch(t, listing(`,{"name":"DISPATCH_MIGRATE_STEP","default":null}`), `: >"$RAN"`)
	ran := filepath.Join(t.TempDir(), "ran")
	server := exec.Command(binary)
	server.Env = []string{"RAN=" + ran}
	if err := os.Chmod(binary, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(testwait.Context(t), binary, server); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("a binary that may not be executed answers %v, want its permission error", err)
	}
	if err := os.Chmod(binary, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Run(testwait.Context(t), binary, server); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("once the binary starts, its step did not run: %v", err)
	}
}

func TestAFailedStepOfDispatchIsAnErrorWithItsOutput(t *testing.T) {
	t.Parallel()
	binary := standInDispatch(t, listing(`,{"name":"DISPATCH_MIGRATE_STEP","default":null}`), "echo told out; echo told err >&2; exit 1")
	err := Run(testwait.Context(t), binary, exec.Command(binary))
	if err == nil || !strings.Contains(err.Error(), "told out\ntold err") || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("a step that exits 1 answers %v, want its exit status and its output", err)
	}
}
