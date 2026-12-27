package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// engine runs the plug-in under the engine's own program, which INCREMENTAL_ENGINE names. It gives the
// tests that ran, and how many times the plug-in analysed the binary.
func (h *host) engine(program, store string) (ran []string, analysed int) {
	h.t.Helper()
	lines, analysed := h.lines(program, store)
	for _, line := range lines {
		// Such as "kept example.com/project TestArea".
		if words := strings.Fields(line); words[0] != "kept" {
			ran = append(ran, words[2])
		}
	}
	slices.Sort(ran)
	return ran, analysed
}

// lines gives what the engine's program says of each unit.
func (h *host) lines(program, store string, options ...string) (lines []string, analysed int) {
	h.t.Helper()
	cmd := exec.Command(program, slices.Concat([]string{"run", "--store", store, "--root", h.root}, options, []string{"--", os.Args[0]})...)
	cmd.Env = append(h.environ(), "GOTESTS_PLUGIN="+strings.Join(h.args, "\n"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("the engine: %v\n%s%s", err, out, stderr.String())
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), strings.Count(stderr.String(), "gotests: analysed ")
}

func TestAnEditRunsTheSameTestsUnderTheEngine(t *testing.T) {
	program := os.Getenv("INCREMENTAL_ENGINE")
	if program == "" {
		t.Skip("INCREMENTAL_ENGINE names no program")
	}
	h := newHost(t)
	h.env = []string{"GOWORK=off"}
	store := t.TempDir()
	edits(h, func() []string {
		ran, _ := h.engine(program, store)
		return ran
	})
}

// The engine keeps the analysis of a binary while what the plug-in says it rests on has not changed. So a
// file or a variable that is missing from that list keeps a test wrongly, and nothing else shows it.
func TestTheEngineAsksAgainWhereSomethingBehindAnAnswerChanged(t *testing.T) {
	program := os.Getenv("INCREMENTAL_ENGINE")
	if program == "" {
		t.Skip("INCREMENTAL_ENGINE names no program")
	}
	h := newHost(t)
	// Without a workspace, nothing above the project is behind the analysis. Other programs make files there.
	h.env = []string{"GOWORK=off"}
	store := t.TempDir()
	h.engine(program, store)
	expect := func(what string, analysed int, tests ...string) {
		t.Helper()
		ran, times := h.engine(program, store)
		if len(tests) == 0 {
			tests = []string{"TestSkips"}
		} else if tests[0] == "all" && len(ran) == 12 {
			tests = ran
		}
		slices.Sort(tests)
		if !slices.Equal(ran, tests) {
			t.Errorf("after %s these ran: %v, want %v", what, ran, tests)
		}
		if times != analysed {
			t.Errorf("after %s the plug-in analysed the binary %d times, want %d", what, times, analysed)
		}
	}
	// A test that skips itself runs each time, and a run needs the analysis.
	expect("no edit", 1)
	h.write("shape/aaa.go", "package shape\n\nfunc init() {}\n")
	expect("a new first file with an empty init", 1, "all")
	h.write("shape/special.go", "//go:build special\n\npackage shape\n\nvar Loaded = make([]int, len(\"x\"))\n")
	expect("a new file that the build tags leave out", 1)
	h.edit("shape/special.go", "//go:build special\n", "")
	expect("an edit that brings a left-out file in", 1, "all")
	h.write("shape/named_windows.go", "package shape\n\nvar Named = make([]int, len(\"x\"))\n")
	expect("a new file of another system", 1)
	// Nothing but the variable changes here, so nothing else can make the engine ask again.
	h.env = append(h.env, "GOFLAGS=-tags=special")
	expect("a variable that changes how the go command builds", 1, "all")
	h.edit("go.mod", "go 1.24", "go 1.25")
	expect("the language version of the module", 1, "all")

	h.edit("project_test.go", `func TestSkips(t *testing.T) { t.Skip("not today") }`, "")
	h.kept(program, store)
}
