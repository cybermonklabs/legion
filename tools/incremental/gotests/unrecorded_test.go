package main

import (
	"slices"
	"strings"
	"testing"
)

// endsOf gives how each test ended and its name, from what the engine says of it: "kept example.com/project TestOne: ...".
func endsOf(lines []string) (all []string) {
	for _, line := range lines {
		words := strings.Fields(line)
		if len(words) < 3 {
			all = append(all, line)
			continue
		}
		all = append(all, words[0]+" "+strings.TrimSuffix(words[2], ":"))
	}
	slices.Sort(all)
	return all
}

// Where nobody records a run, nothing of it is kept, so the tests of a package share a process as under go test: what they make once
// for all of them is made once. The records of single tests, which a recorded run made, hold in such a run all the same.
func TestWhatNobodyRecordsRunsInOneProcessForEachPackage(t *testing.T) {
	t.Parallel()
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{"p.go": "package project\n\nfunc One() int { return 1 }\n\nfunc Two() int { return 2 }\n", "p_test.go": `package project

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("this is process", os.Getpid())
	os.Exit(m.Run())
}

func TestOne(t *testing.T) {
	if One() < 1 {
		t.Fatal(One())
	}
}

func TestTwo(t *testing.T) {
	if Two() < 2 {
		t.Fatal(Two())
	}
}
`})
	run := func(what string, blind bool, processes int, want ...string) {
		t.Helper()
		h.blind = blind
		lines, said, _ := h.try("run", engine, store)
		if got := endsOf(lines); !slices.Equal(got, want) {
			t.Errorf("%s: the engine says %q, want %q", what, got, want)
		}
		if n := strings.Count(said, "this is process "); n != processes {
			t.Errorf("%s: the tests ran in %d processes, want %d\n%s", what, n, processes, said)
		}
	}
	run("nobody records it", true, 1, "ran TestOne", "ran TestTwo")
	run("nobody recorded the run before", true, 1, "ran TestOne", "ran TestTwo")
	run("it is recorded", false, 2, "ran TestOne", "ran TestTwo")
	run("nobody records it, and all has a record", true, 0, "kept TestOne", "kept TestTwo")
	h.edit("p.go", "return 1", "return 10")
	run("nobody records it, and one test has no record", true, 1, "kept TestTwo", "ran TestOne")
	run("the same once more", true, 1, "kept TestTwo", "ran TestOne")
	run("it is recorded, and one test has no record", false, 1, "kept TestTwo", "ran TestOne")
	run("nobody records it, and all has a record again", true, 0, "kept TestOne", "kept TestTwo")
}

// In one process a test can pass because of what another one left there. Such a result is never kept: the recorded run gives the
// test a process of its own, and it fails.
func TestATestThatPassesBecauseOfItsNeighbourIsNotKept(t *testing.T) {
	t.Parallel()
	engine := program(t)
	for what, way := range map[string]struct{ leaves, needs string }{
		"a variable":  {`os.Setenv("LEFT_BEHIND", "x")`, `os.Getenv("LEFT_BEHIND") == "x"`},
		"a directory": {`os.Chdir("below")`, `there("only-here.txt")`},
	} {
		h := only(t, map[string]string{"below/only-here.txt": "x", "p_test.go": `package project

import (
	"os"
	"testing"
)

func there(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

func TestALeaves(t *testing.T) {
	if err := ` + way.leaves + `; err != nil {
		t.Fatal(err)
	}
}

func TestBNeeds(t *testing.T) {
	if !(` + way.needs + `) {
		t.Fatal("nobody left it here", there("only-here.txt"))
	}
}
`})
		// A test of which something that its record has changed starts before the others, in a process of its own.
		store := t.TempDir()
		for _, one := range []struct {
			what  string
			blind bool
			want  []string
		}{
			{"nobody records it", true, []string{"ran TestALeaves", "ran TestBNeeds"}},
			{"nobody recorded the run before", true, []string{"ran TestALeaves", "ran TestBNeeds"}},
			{"it is recorded", false, []string{"failed TestBNeeds", "ran TestALeaves"}},
			// The neighbour is kept now, so nobody leaves anything.
			{"nobody records it after that", true, []string{"failed TestBNeeds", "kept TestALeaves"}},
		} {
			h.blind = one.blind
			lines, said, _ := h.try("run", engine, store)
			if got := endsOf(lines); !slices.Equal(got, one.want) {
				t.Errorf("%s, %s: the engine says %q, want %q\n%s", what, one.what, got, one.want, said)
			}
		}
	}
}
