package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Where nobody records a run, nothing of it is kept, so the tests of a package share a process as under go test: what they make once
// for all of them is made once. The records of single tests, which a recorded run made, hold in such a run all the same.
func TestWhatNobodyRecordsRunsInOneProcessForEachPackage(t *testing.T) {
	engine, store := program(t), t.TempDir()
	numbers := filepath.Join(t.TempDir(), "numbers")
	h := only(t, map[string]string{"p.go": "package project\n\nfunc One() int { return 1 }\n\nfunc Two() int { return 2 }\n", "p_test.go": `package project

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	to, err := os.OpenFile(` + strconv.Quote(numbers) + `, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = fmt.Fprintln(to, os.Getpid())
	}
	if err != nil {
		panic(err)
	}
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
		if err := os.Remove(numbers); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		h.blind = blind
		lines, _ := h.lines(engine, store)
		var ends []string
		for _, line := range lines {
			words := strings.Fields(line)
			ends = append(ends, words[0]+" "+strings.TrimSuffix(words[2], ":"))
		}
		slices.Sort(ends)
		if !slices.Equal(ends, want) {
			t.Errorf("%s: the engine says %q, want %q", what, ends, want)
		}
		started, err := os.ReadFile(numbers)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if n := len(strings.Fields(string(started))); n != processes {
			t.Errorf("%s: the tests ran in %d processes, want %d", what, n, processes)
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
