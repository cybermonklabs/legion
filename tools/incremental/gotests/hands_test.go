package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goBetween puts a script with the name of the go command first in the PATH of h. Before each build it runs these lines, in which
// $here is a directory for them.
func goBetween(t *testing.T, h *host, lines string) (here string) {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	here = t.TempDir()
	script := "#!/bin/sh\nhere='" + here + "'\ncase \" $* \" in *\" -overlay\"*) " + lines + " ;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(here, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	h.env = append(h.env, "PATH="+here+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return here
}

// The build is the work of the head. If that is gone, nobody can say what its tests used, so the run has to end and to keep nothing.
func TestARunWhoseHeadIsKilledEndsAndKeepsNothing(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n"})
	here := goBetween(t, h, `tr '\0' ' ' </proc/$PPID/cmdline >"$here/parent"; if [ -e "$here/kill" ]; then rm "$here/kill"; kill -9 $PPID; exit 1; fi`)
	if err := os.WriteFile(filepath.Join(here, "kill"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	lines, said, err := h.try("run", engine, store)
	if parent, readErr := os.ReadFile(filepath.Join(here, "parent")); readErr != nil || !strings.Contains(string(parent), " head ") {
		t.Fatalf("UNKNOWN: the build was not started by a head outside, but by %q (%v)\n%s", parent, readErr, said)
	}
	if err == nil {
		t.Errorf("the run ends well though its head was killed: %q\n%s", lines, said)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "ran ") || strings.HasPrefix(line, "kept ") {
			t.Errorf("a result counts though the head was killed: %q", line)
		}
	}
	if !strings.Contains(said+strings.Join(lines, "\n"), "ended too early") {
		t.Errorf("nobody says why the run ended: %q\n%s", lines, said)
	}
	if took := time.Since(began); took > headWait {
		t.Errorf("the run took %v to end", took)
	}
	for _, want := range []string{"ran ", "kept "} {
		if lines, said, err := h.try("run", engine, store); err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], want) {
			t.Errorf("a run after it says %q and ends with %v, want one test that it %s\n%s", lines, err, strings.TrimSpace(want), said)
		}
	}
}

// The output of a test is a pipe that the head made and the hands gave to the test. A program that does not know of pipes that never
// wait loses what does not fit.
func TestAProgramBelowATestCanPrintMoreThanThePipeHolds(t *testing.T) {
	h := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"os/exec"
	"testing"
)

func TestPrints(t *testing.T) {
	prints := exec.Command("seq", "2000000")
	prints.Stdout, prints.Stderr = os.Stdout, os.Stderr
	if err := prints.Run(); err != nil {
		t.Error(err)
	}
}
`})
	if lines, said, err := h.try("run", program(t), t.TempDir()); err != nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "ran ") {
		t.Errorf("the engine says %q and ends with %v\n%.2000s", lines, err, said)
	}
}
