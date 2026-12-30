package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Each test of this project writes when it begins and when it ends.
var orderly = map[string]string{
	"b_test.go": `package project

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func says(name string) func() {
	say := func(what string) {
		f, err := os.OpenFile(os.Getenv("ORDER"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			panic(err)
		}
		defer f.Close()
		fmt.Fprintln(f, name, what)
	}
	say("begins")
	time.Sleep(300 * time.Millisecond)
	return func() { say("ends") }
}

func TestZ(t *testing.T)     { defer says("TestZ")() }
func TestSideA(t *testing.T) { t.Parallel(); defer says("TestSideA")() }
func TestA(t *testing.T)     { defer says("TestA")() }
func TestSideB(t *testing.T) { t.Parallel(); defer says("TestSideB")() }
func FuzzF(f *testing.F)     { defer says("FuzzF")(); f.Fuzz(func(*testing.T, int) {}) }
func ExampleE() {
	defer says("ExampleE")()
	// Output:
}
`,
	"a_test.go": `package project

import "testing"

func TestM(t *testing.T) { defer says("TestM")() }

// Nobody can say of these before they run that they call t.Parallel, or what they do before that.
func TestIf(t *testing.T) {
	if len(t.Name()) > 1 {
		t.Parallel()
	}
	defer says("TestIf")()
}
func TestAfter(t *testing.T) {
	_ = t.TempDir()
	t.Parallel()
	defer says("TestAfter")()
}
`,
	"a_x_test.go": `package project_test

import (
	"os/exec"
	"testing"
)

// The sleep is that of the other tests, for this package cannot call says.
func TestB(t *testing.T) {
	if err := exec.Command("sh", "-c", "echo TestB begins >> $ORDER; sleep 0.3; echo TestB ends >> $ORDER").Run(); err != nil {
		t.Fatal(err)
	}
}
`,
}

// ranAs gives the tests in the order in which they began, and each pair that ran at the same time.
func ranAs(t *testing.T, file string) (order []string, beside map[[2]string]bool) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	beside = map[[2]string]bool{}
	open := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		name, what, _ := strings.Cut(strings.TrimSpace(line), " ")
		if what == "ends" {
			delete(open, name)
			continue
		}
		for other := range open {
			beside[[2]string{min(name, other), max(name, other)}] = true
		}
		open[name] = true
		order = append(order, name)
	}
	return order, beside
}

func TestTheTestsOfAPackageRunInTheOrderOfGoTest(t *testing.T) {
	h := only(t, orderly)
	logged := func(name string) string {
		file := filepath.Join(t.TempDir(), name)
		h.env = append(h.env, "ORDER="+file)
		return file
	}
	unsure := func(name string) bool { return name == "TestIf" || name == "TestAfter" }
	alone := []string{"TestM", "TestZ", "TestA", "TestB"}
	for _, way := range []struct {
		name string
		args []string
		both bool
	}{{"as it is", nil, true}, {"one at a time", []string{"-parallel", "1"}, false}} {
		file := logged("go test")
		cmd := exec.Command("go", append([]string{"test", "-count=1", "-vet=off"}, append(slices.Clone(way.args), ".")...)...)
		cmd.Dir, cmd.Env = h.root, h.environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		theirs, theirPairs := ranAs(t, file)

		file = logged("plug-in")
		args := h.args
		h.args = append(slices.Clone(args), way.args...)
		h.records = map[string]kept{}
		for unit, word := range h.settleAll() {
			if word != "done" {
				t.Errorf("%s: %s %s", way.name, unit, word)
			}
		}
		h.args = args
		ours, ourPairs := ranAs(t, file)

		sides := [2]string{"TestSideA", "TestSideB"}
		if theirPairs[sides] != way.both || ourPairs[sides] != way.both {
			t.Errorf("%s: the two that call t.Parallel run beside each other: %t with go test and %t here, want %t", way.name, theirPairs[sides], ourPairs[sides], way.both)
		}
		for pair := range ourPairs {
			if pair != sides {
				t.Errorf("%s: %v ran beside each other", way.name, pair)
			}
		}
		// go test runs the two unsure ones with those that call t.Parallel.
		sure := func(order []string) (first []string) {
			for _, name := range order {
				if !unsure(name) && !strings.HasPrefix(name, "TestSide") {
					first = append(first, name)
				}
			}
			return first
		}
		if !slices.Equal(sure(ours), sure(theirs)) || !slices.Equal(sure(ours)[:len(alone)], alone) {
			t.Errorf("%s: ran in the order\n%v, and with go test\n%v", way.name, ours, theirs)
		}
		if side, last := slices.Index(ours, "TestSideA"), slices.Index(ours, "TestB"); side < last {
			t.Errorf("%s: a test that calls t.Parallel ran before the others were done: %v", way.name, ours)
		}
	}
}

// go test runs as many packages beside each other as -p says. Here each test waits until those of all five are there.
func TestAsManyPackagesRunBesideEachOtherAsTheUserSays(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 5 {
		t.Skip("the engine opens no more requests at once than there are processors")
	}
	files, there := map[string]string{}, t.TempDir()
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		files[name+"/p_test.go"] = `package p

import (
	"os"
	"testing"
	"time"
)

func TestMeets(t *testing.T) {
	const there = ` + strconv.Quote(there) + `
	if err := os.WriteFile(there+"/` + name + `", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		all, err := os.ReadDir(there)
		if len(all) == 5 {
			return
		}
		if err != nil || time.Now().After(end) {
			t.Fatal(all, err)
		}
	}
}
`
	}
	h := only(t, files)
	h.args = append(h.args, "-p", "5", "./...")
	lines, said, err := h.try("run", program(t), t.TempDir())
	if passed := strings.Count(strings.Join(lines, "\n"), " TestMeets (pass)"); err != nil || passed != 5 {
		t.Errorf("%d of the five tests passed: %v\n%s\n%s", passed, err, strings.Join(lines, "\n"), said)
	}
}

// The engine can ask for tests of one package in several requests, with none of them ended yet.
func TestTwoRequestsForOnePackageKeepItsOrder(t *testing.T) {
	h := only(t, orderly)
	file := filepath.Join(t.TempDir(), "order")
	h.env = append(h.env, "ORDER="+file)
	c := h.start()
	requests := [][]string{{"TestZ", "TestSideA"}, {"TestA", "TestSideB"}, {"TestM"}}
	for i, names := range requests {
		var units []map[string]string
		for _, name := range names {
			units = append(units, map[string]string{"unit": "example.com/project " + name})
		}
		c.say(map[string]any{"run": map[string]any{"id": i + 1, "units": units}})
	}
	for left := len(requests); left > 0; {
		m := c.next()
		if m["done"] != nil {
			left--
		}
		var ran struct{ Unit, Ended string }
		if m["ran"] != nil && (json.Unmarshal(m["ran"], &ran) != nil || ran.Ended != "done") {
			t.Errorf("%s", m["ran"])
		}
	}
	order, beside := ranAs(t, file)
	if len(order) != 5 {
		t.Fatalf("only %v ran", order)
	}
	for pair := range beside {
		if pair != [2]string{"TestSideA", "TestSideB"} {
			t.Errorf("%v ran beside each other: %s", pair, fmt.Sprint(order))
		}
	}
}
