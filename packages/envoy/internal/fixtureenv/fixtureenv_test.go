package fixtureenv_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/testexec"
)

// HostTool answers the program a mise shim first on PATH runs: what mise names for it, or, where
// mise names none, the next program of that name on PATH, the one the shim falls back to. A
// program that is no link to mise is its own answer, and a name PATH does not hold is an error
// naming it. Each shim here is a link named for its tool to a script named mise that answers
// `mise which tool` as mise does and names nothing for any other tool.
func TestHostToolNamesTheProgramBehindAMiseShim(t *testing.T) {
	installs, shims, later := t.TempDir(), t.TempDir(), t.TempDir()
	program := script(t, installs, "tool", "exit 0\n")
	mise := script(t, t.TempDir(), "mise", "[ \"$1 $2\" = 'which tool' ] && echo '"+program+"' && exit 0\nexit 1\n")
	for _, name := range []string{"tool", "unnamed"} {
		if err := os.Symlink(mise, filepath.Join(shims, name)); err != nil {
			t.Fatal(err)
		}
	}
	fallback := script(t, later, "unnamed", "exit 0\n")
	plain := script(t, later, "plain", "exit 0\n")
	t.Setenv("PATH", shims+string(filepath.ListSeparator)+later)
	for name, want := range map[string]string{"tool": program, "unnamed": fallback, "plain": plain} {
		if got, err := fixtureenv.HostTool(name); err != nil || got != want {
			t.Errorf("HostTool(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	if got, err := fixtureenv.HostTool("missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("HostTool(\"missing\") = %q, %v; want an error naming missing", got, err)
	}
}

// script writes an executable shell script named name holding body into dir.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
