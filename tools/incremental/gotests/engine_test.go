package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// given are the variables that the engine gives the plug-in here: what the go command needs, and each that a test sets.
var given = []string{
	"GOTESTS_PLUGIN", "HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME",
	"CC", "CGO_ENABLED", "CPATH", "LD_LIBRARY_PATH",
	"GOCACHE", "GOENV", "GOFLAGS", "GOMODCACHE", "GOPATH", "GOPROXY", "GOROOT", "GOSUMDB", "GOTOOLCHAIN", "GOWORK",
	"HTTP_PROXY", "OWN_CACHE", "PROJECT_NAME", "PROJECT_ROOT", "READER_ACTION", "READER_EARLY", "READER_LATE", "READER_WORDS",
}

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
func (h *host) lines(program, store string) (lines []string, analysed int) {
	h.t.Helper()
	lines, said, err := h.try("run", program, store)
	if err != nil {
		h.t.Fatalf("the engine: %v\n%s%s", err, strings.Join(lines, "\n"), said)
	}
	return lines, strings.Count(said, "gotests: analysed ")
}

// try gives a command of the engine's program, what it says on its standard error, and how it ended.
func (h *host) try(command, program, store string) (lines []string, said string, err error) {
	h.t.Helper()
	args := []string{command, "--store", store, "--root", h.root, "--accept", "plug-in"}
	if command == "run" && !h.blind {
		args = append(args, "--watch")
	}
	if command == "run" && h.forced {
		args = append(args, "--force")
	}
	for _, name := range given {
		if name != h.withheld {
			args = append(args, "--give", name)
		}
	}
	for _, what := range h.accepts {
		args = append(args, "--accept", what)
	}
	cmd := exec.Command(program, slices.Concat(args, []string{"--", os.Args[0]}, h.args)...)
	cmd.Env = append(h.environ(), "GOTESTS_PLUGIN=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	// In a session of its own the engine has no terminal, also where whoever runs this suite has one.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if h.terminal {
		there, end := terminal(h.t)
		cmd.Stdin, cmd.SysProcAttr.Setctty, cmd.SysProcAttr.Ctty = there, true, 0
		if !h.quiet {
			cmd.Stderr = there
		}
		defer func() {
			if all := end(); !h.quiet {
				said = all
			}
		}()
	}
	out, err := cmd.Output()
	return strings.Split(strings.TrimSpace(string(out)), "\n"), stderr.String(), err
}

func TestAnEditRunsTheTestsThatUsedWhatItChanged(t *testing.T) {
	t.Parallel()
	engine := program(t)
	h := newHost(t)
	h.env = []string{"GOWORK=off"}
	store := t.TempDir()
	edits(h, func() []string {
		ran, _ := h.engine(engine, store)
		return ran
	})
}

// The engine keeps the analysis of a binary while what the plug-in says it rests on has not changed. So a
// file or a variable that is missing from that list keeps a test wrongly, and nothing else shows it.
func TestTheEngineAsksAgainWhereSomethingBehindAnAnswerChanged(t *testing.T) {
	t.Parallel()
	program := program(t)
	h := newHost(t)
	// Without a workspace, nothing above the project is behind the analysis. Other programs make files there.
	h.env = []string{"GOWORK=off"}
	store := t.TempDir()
	h.kept(program, store)
	expect := func(what string, analysed int, tests ...string) {
		t.Helper()
		ran, times := h.engine(program, store)
		if len(tests) == 1 && tests[0] == "all" && len(ran) == 12 {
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
	// The variable itself runs each test once, whatever the analysis rests on. An analysis from before it shows here.
	expect("no edit after that variable", 0)
	h.edit("go.mod", "go 1.24", "go 1.25")
	expect("the language version of the module", 1, "all")
	expect("no edit, once more", 0)
}
