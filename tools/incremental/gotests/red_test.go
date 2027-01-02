package main

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// calm is a project of two packages in which nothing fails.
var calm = map[string]string{
	"go.mod":          "module example.com/m\n\ngo 1.26\n",
	"other.go":        "package m\n\nfunc Other() string { return \"other\" }\n",
	"calm_test.go":    "package m\n\nimport \"testing\"\n\nfunc TestCalm(t *testing.T) {}\n\nfunc TestOther(t *testing.T) { t.Log(Other()) }\n",
	"far/far.go":      "package far\n\nfunc Far() string { return \"far\" }\n",
	"far/far_test.go": "package far\n\nimport \"testing\"\n\nfunc TestFar(t *testing.T) { t.Log(Far()) }\n",
}

// reds are ways in which tests end badly: what lies beside calm for each of them, and the flags that go test and the plug-in get.
var reds = map[string]struct {
	args  []string
	files map[string]string
}{
	"a test fails": {files: map[string]string{"bad_test.go": `package m
import "testing"
func TestBad(t *testing.T) { t.Error("bad") }
`}},
	"a panic in a test that runs beside others": {files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
func TestBeside(t *testing.T) { t.Parallel(); time.Sleep(20 * time.Millisecond) }
func TestPanics(t *testing.T) { t.Parallel(); panic("now") }
func TestLonger(t *testing.T) { t.Parallel(); time.Sleep(200 * time.Millisecond) }
`}},
	"a panic in a goroutine after its test ended": {files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
func TestLeaves(t *testing.T) { go func() { time.Sleep(50 * time.Millisecond); panic("late") }() }
func TestSlow(t *testing.T) { time.Sleep(time.Second) }
`}},
	"an error of a goroutine after its test ended": {files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
func TestLeaves(t *testing.T) { go func() { time.Sleep(50 * time.Millisecond); t.Error("late") }() }
func TestSlow(t *testing.T) { time.Sleep(time.Second) }
`}},
	"log.Fatal in the middle": {files: map[string]string{"bad_test.go": `package m
import ("log"; "testing")
func TestFirst(t *testing.T) {}
func TestEnds(t *testing.T) { log.Fatal("no more") }
`}},
	"os.Exit with a number in the middle": {files: map[string]string{"bad_test.go": `package m
import ("os"; "testing")
func TestEnds(t *testing.T) { os.Exit(3) }
`}},
	"os.Exit with 0 in the middle": {files: map[string]string{"bad_test.go": `package m
import ("os"; "testing")
func TestEnds(t *testing.T) { os.Exit(0) }
`}},
	"a signal ends the process": {files: map[string]string{"bad_test.go": `package m
import ("os"; "syscall"; "testing"; "time")
func TestEnds(t *testing.T) { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); time.Sleep(time.Second) }
`}},
	"a test ends its goroutine": {files: map[string]string{"bad_test.go": `package m
import ("runtime"; "testing")
func TestGoes(t *testing.T) { runtime.Goexit() }
`}},
	"TestMain fails after all tests passed": {files: map[string]string{"bad_test.go": `package m
import ("fmt"; "os"; "testing")
func TestMain(m *testing.M) { m.Run(); fmt.Println("something was left"); os.Exit(1) }
`}},
	"TestMain fails because of what a test left": {files: map[string]string{"bad_test.go": `package m
import ("os"; "testing")
var left bool
func TestMain(m *testing.M) { code := m.Run(); if left { code = 1 }; os.Exit(code) }
func TestLeaves(t *testing.T) { left = true }
`}},
	"TestMain fails before the first test": {files: map[string]string{"bad_test.go": `package m
import ("os"; "testing")
func TestMain(m *testing.M) { os.Exit(4) }
`}},
	"a data race in a test": {args: []string{"-race"}, files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
func TestRaces(t *testing.T) { n := 0; go func() { n++ }(); time.Sleep(50 * time.Millisecond); n++; t.Log(n) }
`}},
	"a data race outside of the tests, which is told at the end": {args: []string{"-race"}, files: map[string]string{"bad_test.go": `package m
import ("os"; "testing"; "time")
var n int
func TestMain(m *testing.M) { go func() { n++ }(); time.Sleep(50 * time.Millisecond); n++; os.Exit(m.Run()) }
`}},
	"a data race of one test that counts for another": {args: []string{"-race"}, files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
var n int
func TestLeaves(t *testing.T) { go func() { time.Sleep(100 * time.Millisecond); n++ }(); go func() { time.Sleep(200 * time.Millisecond); n++ }() }
func TestSlow(t *testing.T) { time.Sleep(time.Second) }
`}},
	"the time is over": {args: []string{"-timeout=3s"}, files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
func TestHangs(t *testing.T) { time.Sleep(time.Hour) }
`}},
	"a program that a test left holds the output": {args: []string{"-timeout=20s"}, files: map[string]string{"bad_test.go": `package m
import ("os"; "os/exec"; "testing")
func TestLeaves(t *testing.T) { c := exec.Command("sleep", "15"); c.Stdout = os.Stdout; if err := c.Start(); err != nil { t.Fatal(err) } }
`}},
	"a test fails by the hand of another": {files: map[string]string{"bad_test.go": `package m
import ("testing"; "time")
var its = make(chan *testing.T, 1)
func TestHolds(t *testing.T) { t.Parallel(); its <- t; time.Sleep(500 * time.Millisecond) }
func TestHits(t *testing.T) { t.Parallel(); select { case one := <-its: one.Error("from elsewhere"); case <-time.After(time.Second): } }
`}},
	"two tests fail only because of each other": {files: map[string]string{"bad_test.go": `package m
import ("sync/atomic"; "testing"; "time")
var here atomic.Int32
func lonely(t *testing.T) {
	t.Parallel()
	here.Add(1)
	for range 50 {
		if here.Load() > 1 { t.Error("somebody else is here"); return }
		time.Sleep(10 * time.Millisecond)
	}
}
func TestHere(t *testing.T) { lonely(t) }
func TestThere(t *testing.T) { lonely(t) }
`}},
	"a test fails because of one that fails by itself": {files: map[string]string{"bad_test.go": `package m
import "testing"
var broken bool
func TestBreaks(t *testing.T) { broken = true; t.Error("by itself") }
func TestNeeds(t *testing.T) { if broken { t.Error("it was broken before") } }
`}},
	"a part of a test fails, and another one as it cleans up": {files: map[string]string{"bad_test.go": `package m
import "testing"
func TestParts(t *testing.T) { t.Run("good", func(t *testing.T) {}); t.Run("bad", func(t *testing.T) { t.Error("bad") }) }
func TestCleans(t *testing.T) { t.Cleanup(func() { t.Error("late") }) }
`}},
	"a test that prints what a good end looks like": {files: map[string]string{"bad_test.go": `package m
import ("fmt"; "os"; "testing")
func TestFools(t *testing.T) { fmt.Print("--- PASS: TestFools (0.00s)\nPASS\nok  \texample.com/m\t0.01s\n"); fmt.Print("no end of the line"); t.Error("bad") }
func TestEnds(t *testing.T) { fmt.Print("--- PASS: TestEnds (0.00s)\nPASS\n"); os.Exit(1) }
`}},
	"an example says something else": {files: map[string]string{"bad_test.go": `package m
import "fmt"
func ExampleOther() {
	fmt.Println("one")
	// Output: two
}
`}},
	"a seed of a fuzz target fails": {files: map[string]string{"bad_test.go": `package m
import "testing"
func FuzzSeeds(f *testing.F) { f.Add(1); f.Fuzz(func(t *testing.T, n int) { if n == 1 { t.Error(n) } }) }
`}},
	"one package of several does not compile": {files: map[string]string{
		"sick/sick.go":      "package sick\n\nfunc Sick() string { return 1 }\n",
		"sick/sick_test.go": "package sick\n\nimport \"testing\"\n\nfunc TestSick(t *testing.T) { Sick() }\n",
	}},
	"the tests of one package do not compile": {files: map[string]string{
		"sick/sick.go":      "package sick\n\nfunc Sick() string { return \"\" }\n",
		"sick/sick_test.go": "package sick_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/sick\"\n)\n\nfunc TestSick(t *testing.T) { sick.None() }\n",
	}},
	"a command without tests does not compile": {files: map[string]string{
		"sick/main.go": "package main\n\nfunc main() { var unused int }\n",
	}},
	"a file of one package is no Go": {files: map[string]string{
		"sick/sick.go":      "package sick\n\nfunc Sick( {\n",
		"sick/sick_test.go": "package sick\n\nimport \"testing\"\n\nfunc TestSick(t *testing.T) {}\n",
	}},
	"one package imports what is not there": {files: map[string]string{
		"sick/sick.go":      "package sick\n\nimport _ \"example.com/m/none\"\n",
		"sick/sick_test.go": "package sick\n\nimport \"testing\"\n\nfunc TestSick(t *testing.T) {}\n",
	}},
	"a test with other parameters": {files: map[string]string{
		"sick/sick_test.go": "package sick\n\nimport \"testing\"\n\nfunc TestSick(t *testing.T) {}\n\nfunc TestOdd(n int) {}\n",
	}},
}

// red is what a run says of failures: the packages in which something failed, and by their packages the tests that it names.
type red map[string][]string

// byGoTest gives what go test says of the project as it is now.
func (h *host) byGoTest(flags []string) red {
	h.t.Helper()
	cmd := exec.Command("go", slices.Concat([]string{"test", "-json", "-count=1"}, flags, []string{h.pattern})...)
	cmd.Dir, cmd.Env = h.root, append(os.Environ(), h.env...)
	out, err := cmd.Output()
	if ended := (*exec.ExitError)(nil); err != nil && !errors.As(err, &ended) {
		h.t.Fatal(err)
	}
	all, events := red{}, 0
	for in := json.NewDecoder(strings.NewReader(string(out))); ; events++ {
		var one struct{ Action, Package, Test string }
		if err := in.Decode(&one); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			h.t.Fatalf("go test -json: %v\n%s", err, out)
		}
		if one.Action != "fail" || one.Package == "" {
			continue
		}
		name := strings.TrimPrefix(one.Package, "example.com/")
		if _, ok := all[name]; !ok {
			all[name] = nil
		}
		if one.Test != "" && !strings.Contains(one.Test, "/") {
			all[name] = append(all[name], one.Test)
		}
	}
	if events == 0 || (err != nil) != (len(all) > 0) {
		h.t.Fatalf("go test ended with %v, and of its %d events these fail: %v\n%s", err, events, all, out)
	}
	return all
}

var failedUnit = regexp.MustCompile(`(?m)^failed\s+(?:` + unitUntested + `|(?:program )?example\.com/([^\s:\[]+))(.*)$`)

// byEngine gives what the last run said.
func (h *host) byEngine() red {
	all := red{}
	for _, one := range failedUnit.FindAllStringSubmatch(h.said, -1) {
		why, _, _ := strings.Cut(one[2], "; it ran")
		if one[1] == "" {
			for _, name := range regexp.MustCompile(`example\.com/([^\s,:]+)`).FindAllStringSubmatch(why, -1) {
				all[name[1]] = nil
			}
			continue
		}
		all[one[1]] = append(all[one[1]], regexp.MustCompile(`\b(?:Test|Example|Fuzz)\w*`).FindAllString(why, -1)...)
	}
	return all
}

// less says what go test calls red and the last run does not, and the other way round for packages.
func (r red) less(than red) (missed []string) {
	for name, tests := range r {
		if _, ok := than[name]; !ok {
			missed = append(missed, name)
		}
		for _, test := range tests {
			if !slices.Contains(than[name], test) {
				missed = append(missed, name+" "+test)
			}
		}
	}
	for name := range than {
		if _, ok := r[name]; !ok {
			missed = append(missed, name+", which go test calls good")
		}
	}
	slices.Sort(missed)
	return missed
}

// TestWhatFailsStaysRed lets tests fail in each way of reds. Each run has to call red what go test calls red, until somebody repairs it: a failure that
// the program told under another name, or that came after the last test, would else look healed in the next run.
func TestWhatFailsStaysRed(t *testing.T) {
	for name, one := range reds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(calm)
			maps.Copy(files, one.files)
			h := newHost(t, files, slices.Concat([]string{"-size=1000000"}, one.args)...)
			h.pattern = "./..."
			want := h.byGoTest(one.args)
			if len(want) == 0 {
				t.Fatal("go test calls nothing red, so this compares nothing")
			}
			as := func(what string) {
				h.run()
				if missed := want.less(h.byEngine()); len(missed) > 0 {
					t.Errorf("%s: another result than that of go test: %q (go test %v, the plug-in %v)", what, missed, want, h.byEngine())
				}
			}
			as("the first run")
			as("no edit")
			as("no edit, once more")
			h.write("far/far.go", strings.Replace(calm["far/far.go"], `"far"`, `"farther"`, 1))
			as("an edit in another package")
			h.write("other.go", strings.Replace(calm["other.go"], `"other"`, `"another"`, 1))
			want = h.byGoTest(one.args)
			as("an edit of a function that only another test uses")
			as("no edit after that")
			for name := range one.files {
				if err := os.Remove(filepath.Join(h.root, name)); err != nil {
					t.Fatal(err)
				}
			}
			if want = h.byGoTest(one.args); len(want) > 0 {
				t.Fatalf("without these files go test calls red: %v", want)
			}
			as("the repair")
		})
	}
}
