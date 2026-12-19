// Package fixtureenv is what a test takes out of its own process's environment and what puts it
// back: the module's one place for a helper that changes a variable the test process reads, so a
// test that needs a variable gone leaves the process as it found it, and for the program a test
// hands a command it starts under an environment of its own (HostTool). It is an ordinary package
// rather than a _test.go file because a command is package main and can import no other package's
// test helpers, the reason packages/envoy/internal/cmdtest gives for itself.
//
// The daemon module's package of the same name
// (packages/daemon/internal/fixtureenv) holds Unset and HostTool too, besides the guards that keep
// that module's git and jj off a Legion pod's own workspace. The two are separate packages because
// Go's internal rule reads a path prefix, so neither module can import the other's.
package fixtureenv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Unset takes every variable in names out of the test process's own environment: t.Setenv of an
// empty value, so Go puts back whatever the process held when the test ends, and then
// os.Unsetenv, so code that tells an empty value from an absent one (os.LookupEnv) finds none.
// It is variadic because a test that clears one of these usually clears a set of them together.
// Like t.Setenv, which it uses, it cannot be used in a parallel test. It is for a test and takes
// the test for that reason: a TestMain has no *testing.T, so nothing there would put the
// process's own values back, and a TestMain that wants a variable gone calls os.Unsetenv itself.
func Unset(t testing.TB, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// HostTool is the program name itself on the process's PATH, never a mise shim of it: the path a
// test or a proof command hands a command it starts under a HOME of its own, or with none. A mise
// shim finds its tool's version through its caller's HOME and the directories above its working
// directory, so under another HOME it exits before the program runs ("No version is set for
// shim"), whether it is started by name or by its own path. HostTool takes the first executable
// name on PATH; one that is a link to mise is replaced by what `mise which <name>` prints in this
// process's environment, or, where mise names nothing, by the next name on PATH, the one the shim
// falls back to. Call it before the process's own HOME is replaced. It is the rule of hostTool in
// packages/test-fixtures/src/host-tools.ts and of the daemon module's HostTool, so a test in any of
// them runs the same program.
func HostTool(name string) (string, error) {
	path := os.Getenv("PATH")
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", fmt.Errorf("fixtureenv: resolve %s: %w", candidate, err)
		}
		if filepath.Base(target) != "mise" {
			return candidate, nil
		}
		out, err := exec.Command(target, "which", name).Output()
		if program := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(program) {
			if _, err := os.Stat(program); err == nil {
				return program, nil
			}
		}
	}
	return "", fmt.Errorf("fixtureenv: no %s on PATH that is not a mise shim naming none: %s", name, path)
}
