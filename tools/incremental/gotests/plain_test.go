package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// In one process a test meets what another one left there, so a run that nobody records can ask more than any recorded one of the same
// test. It must not count as one of the test's last runs: else no earlier record would hold again, and all would run after an edit
// that is taken back.
func TestWhatARecordHoldsIsKeptOnceAnEditIsTakenBack(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{
		"p.go": `package project

const step = 1

var state int

func Leave() int { state += step; return state }

func Find() int { return state * step }
`,
		"p_test.go": `package project

import "testing"

func TestALeaves(t *testing.T) { t.Log(Leave()) }

func TestBFinds(t *testing.T) { t.Log(Find()) }
`,
	})
	all, none := []string{"ran TestALeaves", "ran TestBFinds"}, []string{"kept TestALeaves", "kept TestBFinds"}
	run := func(what string, blind bool, want []string) {
		t.Helper()
		h.blind = blind
		lines, said, _ := h.try("run", engine, store)
		if got := endsOf(lines); !slices.Equal(got, want) {
			t.Errorf("%s: the engine says %q, want %q\n%s", what, got, want, said)
		}
	}
	run("it is recorded", false, all)
	run("nothing changed", true, none)
	h.edit("p.go", "step = 1", "step = 2")
	// More runs than the engine looks at records of one test.
	for range 20 {
		run("nobody records the edit", true, all)
	}
	h.edit("p.go", "step = 2", "step = 1")
	run("the edit is taken back", true, none)
}

// A run with the same content as an earlier good one fails. Then the test isn't steady, or its record lacks something, so the good result
// counts no more until a recorded run says which. Here the first test leaves something in the process that both share where nobody
// records.
func TestAFailureWithTheSameContentTakesTheEarlierPassAway(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{"p_test.go": `package project

import (
	"os"
	"testing"
)

func TestALeaves(t *testing.T) { os.Setenv("LEFT_BEHIND", "x") }

func TestBFails(t *testing.T) {
	if os.Getenv("LEFT_BEHIND") != "" {
		t.Fatal("somebody left it here")
	}
}
`})
	for _, one := range []struct {
		what          string
		blind, forced bool
		want          []string
	}{
		{"it is recorded", false, false, []string{"ran TestALeaves", "ran TestBFails"}},
		{"nothing changed", true, false, []string{"kept TestALeaves", "kept TestBFails"}},
		{"all run again, and nobody records it", true, true, []string{"failed TestBFails", "ran TestALeaves"}},
		{"nobody records the run after that", true, false, []string{"kept TestALeaves", "ran TestBFails"}},
		{"it is recorded again", false, false, []string{"kept TestALeaves", "ran TestBFails"}},
		{"nothing changed since", true, false, []string{"kept TestALeaves", "kept TestBFails"}},
	} {
		h.blind, h.forced = one.blind, one.forced
		lines, said, _ := h.try("run", engine, store)
		if got := endsOf(lines); !slices.Equal(got, one.want) {
			t.Errorf("%s: the engine says %q, want %q\n%s", one.what, got, one.want, said)
		}
	}
}

// The build begins before the analysis does. So it can have read a file before an edit that the analysis has seen.
func TestABuildThatBeganBeforeAnEditIsNotTaken(t *testing.T) {
	const path = "example.com/project"
	h := only(t, map[string]string{"p.go": helped, "p_test.go": answers})
	t.Setenv("GOWORK", "off")
	t.Chdir(h.root)
	p := &plugin{root: h.root, keep: t.TempDir(), last: map[string]*analysed{}, looking: map[string]*sync.Mutex{}, unrecorded: true, building: make(chan struct{}, builders), early: make(chan struct{}, builders)}
	t.Cleanup(p.leaveBegun)
	// As long as a file is new, nobody can tell whether it changed before the build began.
	settle := func() { time.Sleep(5 * tick) }
	for _, one := range []struct {
		what   string
		edit   func()
		taken  bool
		passes bool
	}{
		{"nothing changed since", func() {}, true, true},
		{"a file changed since", func() { h.edit("p.go", `return "one"`, `return "two"`) }, false, false},
	} {
		settle()
		early := p.begin(t.Context(), path, path)
		if early == nil {
			t.Fatal("there is no place for a build")
		}
		<-early.ended
		if early.err != nil {
			t.Fatal(early.err)
		}
		began, err := os.Stat(early.binary)
		if err != nil {
			t.Fatal(err)
		}
		one.edit()
		settle()
		b, err := analyse(t.Context(), h.root, path, p.keep, p.flags)
		if err != nil {
			t.Fatal(err)
		}
		b.begun = early
		binary, err := p.plain(t.Context(), b, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if name := filepath.Base(binary); name != "project.test" {
			t.Errorf("%s: the binary is %s", one.what, name)
		}
		got, err := os.Stat(binary)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(began, got) != one.taken {
			t.Errorf("%s: the binary that began before the analysis is taken: %t, want %t", one.what, !one.taken, one.taken)
		}
		if said, err := exec.Command(binary).CombinedOutput(); (err == nil) != one.passes {
			t.Errorf("%s: the tests end with %v, want a pass: %t\n%s", one.what, err, one.passes, said)
		}
	}
}
