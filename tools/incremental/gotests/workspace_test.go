package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// standIn puts a program with the name go before the others, which does what go does. In the directory above the project it does in sh what after says once
// the first "go env -json" ended, and what before says each time before the packages are listed.
func standIn(t *testing.T, h *host, after, before string) (above string) {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	// In the directory above the project something comes and goes, so it lies elsewhere: the engine could not tell either whether another go was there.
	dir, err := os.MkdirTemp("", "standin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	came := filepath.Join(t.TempDir(), "came")
	above = filepath.Dir(h.root)
	text := fmt.Sprintf(`#!/bin/sh
case "$*" in "list -e -buildvcs"*) (cd %[2]q && %[5]s) ;; esac
%[1]q "$@"
code=$?
if [ "$*" = "env -json" ] && [ ! -e %[3]q ]; then
	: >%[3]q
	(cd %[2]q && %[4]s)
fi
exit $code
`, real, above, came, after, before)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	h.env = []string{"GOWORK=", "PATH=" + dir + string(filepath.ListSeparator) + os.Getenv("PATH")}
	h.t.Cleanup(func() {
		if _, err := os.Stat(came); err != nil {
			t.Error("nobody asked for the settings as this test expects it, so it shows nothing:", err)
		}
	})
	return above
}

// TestAProgramIsKeptWhereNoWorkspaceIs lets something come and go in the directory above the project while its program is built. The engine cannot tell
// then whether a workspace was there for a while, and the plug-in can.
func TestAProgramIsKeptWhereNoWorkspaceIs(t *testing.T) {
	h := newHost(t, calm)
	above := standIn(t, h, ": >something && rm something", ":")
	h.expect("nothing was there", "program m", "m TestCalm", "m TestOther")
	h.expect("no edit")
	if err := os.WriteFile(filepath.Join(above, "go.work"), []byte("go 1.26\n\nuse ./"+filepath.Base(h.root)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ran := h.run(); !slices.Contains(ran, "program m") {
		t.Errorf("a workspace came, and these ran: %q", ran)
	}
	h.expect("no edit, once more")
}

// TestAProgramIsKeptWhereItsWorkspaceStays has a project two directories below its workspace, as a repository has several. While the program is built,
// something comes and goes in the directory above that of the workspace, and in the one above that, as where both hold temporary files. The engine
// cannot tell then whether another workspace was there for a while, and the plug-in says what it read.
func TestAProgramIsKeptWhereItsWorkspaceStays(t *testing.T) {
	h := below(t)
	standIn(t, h, ": >../../something && rm ../../something && : >../../../something && rm ../../../something", ":")
	h.expect("nothing was there", "program m", "m TestCalm", "m TestOther")
	h.expect("no edit")
	h.write("../../go.work", "go 1.26\n\n// Another one.\nuse ./packages/m\n")
	if ran := h.run(); !slices.Contains(ran, "program m") {
		t.Errorf("the workspace is another one, and these ran: %q", ran)
	}
	h.expect("no edit, once more")
}

// TestAWorkspaceThatChangedMeanwhileCounts is the same with a workspace that changes while the program is built.
func TestAWorkspaceThatChangedMeanwhileCounts(t *testing.T) {
	h := below(t)
	standIn(t, h, "echo '// Another one.' >>../go.work", ":")
	h.expect("nothing was there", "program m", "m TestCalm", "m TestOther")
	if ran := h.run(); !slices.Contains(ran, "program m") {
		t.Errorf("the workspace changed while the program was built, and then these ran: %q", ran)
	}
	h.expect("no edit")
}

// below has the project two directories below its workspace.
func below(t *testing.T) *host {
	h := newHost(t, nil)
	h.root = filepath.Join(h.root, "all", "repository", "packages", "m")
	for name, text := range calm {
		h.write(name, text)
	}
	h.write("../../go.work", "go 1.26\n\nuse ./packages/m\n")
	return h
}

// TestAWorkspaceThatCameAndWentWasNotUsed lets a workspace come after the go command looked for one, and go before the packages are listed again. It names a
// directory that is not there, so each go command that finds it fails.
func TestAWorkspaceThatCameAndWentWasNotUsed(t *testing.T) {
	h := newHost(t, calm)
	standIn(t, h, `printf 'go 1.26\n\nuse ./none\n' >go.work`, "rm -f go.work")
	h.expect("a workspace came and went while it ran", "program m", "m TestCalm", "m TestOther")
	h.expect("no edit")
}
