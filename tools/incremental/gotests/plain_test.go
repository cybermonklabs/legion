package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
	// go test starts this program in place of the test binary.
	t.Setenv("GOTESTS_PLUGIN", "1")
	t.Chdir(h.root)
	keep := t.TempDir()
	builds := newPlains(t.Context(), h.root, flags{}, 2, 2)
	t.Cleanup(builds.close)
	of := listed{Name: path, Path: path, Dir: h.root}
	// As long as a file is new, nobody can tell whether it changed before the build began.
	settle := func() { elapses(t, 5*tick) }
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
		early := builds.begin(of)
		if early == nil {
			t.Fatal("there is no place for a build")
		}
		<-early.ready
		if early.err != nil {
			t.Fatal(early.err)
		}
		one.edit()
		settle()
		b, err := analyse(t.Context(), h.root, path, keep, flags{}, early)
		if err != nil {
			t.Fatal(err)
		}
		got, done := builds.take(of, b.isOlderThan)
		<-got.ready
		if got.err != nil {
			t.Fatal(got.err)
		}
		if name := filepath.Base(got.binary); name != "project.test" {
			t.Errorf("%s: the binary is %s", one.what, name)
		}
		if (got == early) != one.taken {
			t.Errorf("%s: the build that began before the analysis is taken: %t, want %t", one.what, got == early, one.taken)
		}
		if said, err := exec.Command(got.binary).CombinedOutput(); (err == nil) != one.passes {
			t.Errorf("%s: the tests end with %v, want a pass: %t\n%s", one.what, err, one.passes, said)
		}
		done()
	}
}

const several = "package %s\n\nimport (\n\t\"testing\"\n\n\t\"example.com/project/step\"\n)\n\nfunc TestStep(t *testing.T) {\n\tif step.Size() > 2 {\n\t\tt.Fatal(step.Size())\n\t}\n}\n"

// packages gives a project with these packages, whose tests use one more.
func packages(t *testing.T, names ...string) *host {
	t.Helper()
	files := map[string]string{"step/step.go": "package step\n\nfunc Size() int { return 1 }\n\nfunc Unused() int { return 1 }\n"}
	for _, name := range names {
		files[name+"/p_test.go"] = fmt.Sprintf(several, name)
	}
	return only(t, files)
}

// To analyse a package takes longer than to build it, and says only whether a record holds. So where there is none, nothing is analysed, and
// the packages are built by one go command, as under go test.
func TestWithoutARecordNothingIsAnalysed(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := packages(t, "a", "b", "c", "d")
	// With one place for each package at a time nothing may wait for a package that comes later.
	h.args = append(h.args, "-p", "1")
	run := func(what string, blind bool, analysed, commands int, want string) {
		t.Helper()
		h.blind = blind
		lines, said, _ := h.try("run", engine, store)
		for i, line := range lines {
			lines[i] = strings.Fields(line)[0]
		}
		if got := strings.Join(lines, " "); got != want {
			t.Errorf("%s: the engine says %q, want %q\n%s", what, got, want, said)
		}
		if got := strings.Count(said, "gotests: analysed "); got != analysed {
			t.Errorf("%s: %d packages are analysed, want %d\n%s", what, got, analysed, said)
		}
		if got := strings.Count(said, "gotests: one go command builds "); commands >= 0 && got != commands {
			t.Errorf("%s: %d go commands build the packages, want %d\n%s", what, got, commands, said)
		}
	}
	run("nothing is there", true, 0, 1, "ran ran ran ran")
	run("nothing is recorded", true, 0, 1, "ran ran ran ran")
	run("it is recorded", false, 4, 0, "ran ran ran ran")
	run("nothing changed", true, 0, 0, "kept kept kept kept")
	h.edit("step/step.go", "func Unused() int { return 1 }", "func Unused() int { return 2 }")
	run("what no test uses changed", true, 4, -1, "kept kept kept kept")
	h.edit("step/step.go", "func Size() int { return 1 }", "func Size() int { return 2 }")
	run("what each test uses changed", true, 4, -1, "ran ran ran ran")
}

// howEnded gives how the engine says that each unit ended, without its reasons.
func howEnded(lines []string) []string {
	short := make([]string, len(lines))
	for i, line := range lines {
		words := strings.Fields(line)
		short[i] = strings.TrimSuffix(strings.Join(words[:min(3, len(words))], " "), ":")
	}
	slices.Sort(short)
	return short
}

// go test says of a package that it does not build, and goes on with the others. So does the engine, whether it records or not. What it
// recorded before that edit holds again once the edit is taken back.
func aPackageThatDoesNotBuildFailsAlone(t *testing.T, rows share) {
	t.Helper()
	engine := program(t)
	const a, b, other, none = " example.com/project/a TestStep", " example.com/project/b TestStep", " example.com/project/c TestStep", " example.com/project/d [setup"
	for row, c := range []struct{ what, file, text, says, fails string }{
		{"a value of another type", "b/p.go", "package b\n\nimport \"example.com/project/step\"\n\nvar text string = step.Size()\n", "cannot use step.Size()", b},
		{"a file that is no Go", "b/p.go", "package b\n\nfunc {\n", "p.go:3", b},
		{"a test file that is no Go", "b/x_test.go", "package b\n\nfunc {\n", "x_test.go:3", b},
		{"a test file without its first line", "b/x_test.go", "This is no Go.\n", "x_test.go:1", b},
		{"two packages in one directory", "b/p.go", "package other\n", "found packages", b},
		{"a package that is not there", "b/p.go", "package b\n\nimport _ \"example.com/project/nowhere\"\n", "package example.com/project/nowhere", b},
		{"a file to embed that is not there", "b/p.go", "package b\n\nimport _ \"embed\"\n\n//go:embed nothing.txt\nvar text string\n", "nothing.txt", b},
		{"a package of which nobody can say the tests", "d/x_test.go", "package d\n\nfunc {\n", "x_test.go:3", none},
	} {
		if !rows.has(row) {
			continue
		}
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recorded=%t", c.what, recorded), func(t *testing.T) {
				h, store := packages(t, "a", "b", "c"), t.TempDir()
				h.blind = !recorded
				run := func(what string, is map[string]string) string {
					t.Helper()
					lines, said, err := h.try("run", engine, store)
					want, fails := []string{}, false
					for unit, how := range is {
						want, fails = append(want, how+unit), fails || how == "failed"
					}
					slices.Sort(want)
					if fails != (err != nil) || !slices.Equal(howEnded(lines), want) {
						t.Errorf("%s: the engine says %q and ends with %v, want %q and a failure %t\n%s", what, lines, err, want, fails, said)
					}
					return said
				}
				mends := func() {
					if err := os.Remove(filepath.Join(h.root, c.file)); err != nil {
						t.Fatal(err)
					}
				}
				h.write(c.file, c.text)
				is := map[string]string{a: "ran", b: "ran", other: "ran"}
				is[c.fails] = "failed"
				said := run("it does not build", is)
				if got := strings.Count(said, c.says); got < 1 || got > 1 && !recorded {
					t.Errorf("the go command's words are there %d times\n%s", got, said)
				}
				mends()
				if !recorded {
					run("it builds", map[string]string{a: "ran", b: "ran", other: "ran"})
					return
				}
				now := map[string]string{a: "kept", b: "kept", other: "kept"}
				if c.fails == b {
					now[b] = "ran"
				}
				run("it builds", now)
				h.write(c.file, c.text)
				is = map[string]string{a: "kept", b: "kept", other: "kept"}
				is[c.fails] = "failed"
				run("it does not build again", is)
				mends()
				run("it is as it was", map[string]string{a: "kept", b: "kept", other: "kept"})
			})
		}
	}
}

func TestAPackageThatDoesNotBuildFailsAloneFirst(t *testing.T) {
	aPackageThatDoesNotBuildFailsAlone(t, share{0, 4})
}

func TestAPackageThatDoesNotBuildFailsAloneSecond(t *testing.T) {
	aPackageThatDoesNotBuildFailsAlone(t, share{1, 4})
}

func TestAPackageThatDoesNotBuildFailsAloneThird(t *testing.T) {
	aPackageThatDoesNotBuildFailsAlone(t, share{2, 4})
}

func TestAPackageThatDoesNotBuildFailsAloneFourth(t *testing.T) {
	aPackageThatDoesNotBuildFailsAlone(t, share{3, 4})
}

// An edit can make a binary one that the analysis can't follow, in code that no test uses. Nobody can say then what a test ran, so each has to
// run. Once the edit is taken back the earlier records hold again.
func TestNoTestIsKeptWhereNobodyKnowsWhatIsInTheBinary(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := packages(t, "a", "b")
	run := func(what string, want ...string) {
		t.Helper()
		lines, said, err := h.try("run", engine, store)
		slices.Sort(want)
		if err != nil || !slices.Equal(howEnded(lines), want) {
			t.Errorf("%s: the engine says %q and ends with %v, want %q\n%s", what, lines, err, want, said)
		}
	}
	const a, b = " example.com/project/a TestStep", " example.com/project/b TestStep"
	run("it is recorded", "ran"+a, "ran"+b)
	run("nothing changed", "kept"+a, "kept"+b)
	h.write("a/x.go", "package a\n\nimport _ \"unsafe\"\n\n//go:linkname now runtime.nanotime\nfunc now() int64\n")
	h.write("a/x.s", "")
	run("a function is joined to one of another package", "ran"+a, "kept"+b)
	run("nothing changed since", "ran"+a, "kept"+b)
	for _, name := range []string{"a/x.go", "a/x.s"} {
		if err := os.Remove(filepath.Join(h.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	run("it is as it was", "kept"+a, "kept"+b)
}
