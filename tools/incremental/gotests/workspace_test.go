package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// standIn puts a program with the name go before the others, which does what go does, and after the first "go env -json" what these lines of sh say.
// above is the directory above the project.
func standIn(t *testing.T, h *host, lines string) (above string) {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	above = filepath.Dir(h.root)
	text := fmt.Sprintf("#!/bin/sh\n%q \"$@\"\ncode=$?\nif [ \"$*\" = \"env -json\" ] && [ ! -e %q ]; then\n: >%q\ncd %q\n%s\nfi\nexit $code\n",
		real, filepath.Join(dir, "came"), filepath.Join(dir, "came"), above, lines)
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	h.env = []string{"GOWORK=", "PATH=" + dir + string(filepath.ListSeparator) + os.Getenv("PATH")}
	return above
}

// TestAProgramIsKeptWhereNoWorkspaceIs lets something come and go in the directory above the project while its program is built. The engine cannot tell
// then whether a workspace was there for a while, and the plug-in can.
func TestAProgramIsKeptWhereNoWorkspaceIs(t *testing.T) {
	h := newHost(t, calm)
	above := standIn(t, h, ": >something; rm something")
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

// TestAWorkspaceThatComesDuringARunIsNotOfThisRun lets a workspace come after the go command looked for one. It names a directory that is not there, so
// each go command that finds it fails.
func TestAWorkspaceThatComesDuringARunIsNotOfThisRun(t *testing.T) {
	h := newHost(t, calm)
	above := standIn(t, h, "printf 'go 1.26\\n\\nuse ./none\\n' >go.work")
	h.expect("a workspace came while it ran", "program m", "m TestCalm", "m TestOther")
	if err := os.Remove(filepath.Join(above, "go.work")); err != nil {
		t.Fatal(err)
	}
	h.expect("it went again")
}
