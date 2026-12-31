package rectest_test

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/reusego/rechook"
	"github.com/sjawhar/legion/tools/incremental/gotests/reusego/rechook/rectest"
)

var marks = rechook.Package("example.com/rectest", declarations(), hashes(), make([]string, len(declarations())), 0)

var elsewhere = rechook.Package("example.com/helper", []string{"example.com/helper.Helped"}, []string{"h-helped"}, []string{""}, 0)

func declarations() []string {
	ids := make([]string, 10)
	for at := range ids {
		ids[at] = "example.com/rectest.d" + strconv.Itoa(at)
	}
	return ids
}

func hashes() []string {
	held := make([]string, 10)
	for at := range held {
		held[at] = "h" + strconv.Itoa(at)
	}
	return held
}

type line struct {
	Kind    string      `json:"kind"`
	Base    int         `json:"base"`
	Path    string      `json:"path"`
	Skipped int         `json:"skipped"`
	Decls   []string    `json:"decls"`
	Hashes  []string    `json:"hashes"`
	Parts   []string    `json:"parts"`
	Package string      `json:"package"`
	Result  string      `json:"result"`
	IDs     string      `json:"ids"`
	Seen    [][2]string `json:"seen"`

	Parallel int `json:"parallel"`
}

func child(t *testing.T, pattern string, pass bool) []line {
	t.Helper()
	return childWith(t, pattern, pass)
}

// childWith runs the tests that pattern names in a recording child, with these variables more, and gives the
// lines of the file it writes.
func childWith(t *testing.T, pattern string, pass bool, env ...string) []line {
	t.Helper()
	return childIn(t, t.TempDir(), pattern, pass, env...)
}

// childVariable is set in the child alone. Another program can record the process that starts it as well.
const childVariable = "RECTEST_CHILD"

func isChild() bool { return os.Getenv(childVariable) != "" }

// childIn is childWith where the file stands in dir.
func childIn(t *testing.T, dir, pattern string, pass bool, env ...string) []line {
	t.Helper()
	if isChild() {
		t.Skip("this process is the recorded child")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "-test.run="+pattern)
	// Another recorder can have a copy of the hook in this binary. In the child it would put its own label where the hook under
	// test has one, so it is told of nothing there.
	run.Env = slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return strings.Contains(name, "_RECORD_")
	})
	run.Env = append(append(run.Env, childVariable+"=1", "LEGION_RECORD_RAW="+dir), env...)
	out, err := run.CombinedOutput()
	if pass != (err == nil) {
		t.Fatalf("the child of %s ended with %v, and it should %s:\n%s", pattern, err, map[bool]string{true: "pass", false: "fail"}[pass], out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("the child of %s left %d files in %s, and a process writes one:\n%s", pattern, len(entries), dir, out)
	}
	if want := strconv.Itoa(run.Process.Pid) + ".jsonl"; entries[0].Name() != want {
		t.Fatalf("the child wrote %s, and its process id names %s", entries[0].Name(), want)
	}
	data, err := os.ReadFile(dir + "/" + entries[0].Name())
	if err != nil {
		t.Fatal(err)
	}
	var lines []line
	for _, text := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		var held line
		if err := json.Unmarshal([]byte(text), &held); err != nil {
			t.Fatalf("%s does not parse: %v", text, err)
		}
		lines = append(lines, held)
	}
	return lines
}

func records(t *testing.T, lines []line) map[string][]int {
	t.Helper()
	held := map[string][]int{}
	for _, line := range lines {
		if line.Kind != "test" {
			continue
		}
		name := strings.Join(line.Parts, "/")
		if _, twice := held[name]; twice {
			t.Fatalf("%s has two lines, and each test has one", name)
		}
		held[name] = decode(t, line.IDs)
	}
	return held
}

func decode(t *testing.T, encoded string) []int {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	last := 0
	for at := 0; at < len(data); {
		delta, size := binary.Uvarint(data[at:])
		if size <= 0 {
			t.Fatalf("%q stops mid-number at byte %d", encoded, at)
		}
		at += size
		last += int(delta)
		ids = append(ids, last)
	}
	return ids
}

func TestTheRawFileOfATwoTestRunHoldsALineOfEachTestAndOneOfThePackage(t *testing.T) {
	lines := child(t, "^(TestRecordedFirst|TestRecordedSecond)$", true)
	want := []line{
		{Kind: "pkg", Base: 0, Path: "example.com/rectest", Decls: declarations(), Hashes: hashes()},
		{Kind: "test", Parts: []string{"TestRecordedFirst", "inner"}, Package: "example.com/rectest", Result: "pass", IDs: "AAE="},
		{Kind: "test", Parts: []string{"TestRecordedFirst"}, Package: "example.com/rectest", Result: "pass", IDs: "AAEB"},
		{Kind: "test", Parts: []string{"TestRecordedSecond"}, Package: "example.com/rectest", Result: "pass", IDs: "Aw=="},
	}
	if len(lines) != len(want) {
		t.Fatalf("the file holds %d lines, and wants %d:\n%v", len(lines), len(want), lines)
	}
	for at := range want {
		if lines[at].Kind != want[at].Kind || !slices.Equal(lines[at].Parts, want[at].Parts) || lines[at].Package != want[at].Package ||
			lines[at].Result != want[at].Result || lines[at].IDs != want[at].IDs ||
			lines[at].Base != want[at].Base || lines[at].Path != want[at].Path || lines[at].Skipped != want[at].Skipped ||
			!slices.Equal(lines[at].Decls, want[at].Decls) || !slices.Equal(lines[at].Hashes, want[at].Hashes) {
			t.Fatalf("line %d is %v, and wants %v", at+1, lines[at], want[at])
		}
	}
}

func TestASubtestHoldsItsOwnMarksTheOnesAroundItAndTheOnesBelowIt(t *testing.T) {
	held := records(t, child(t, "^TestRecordedNesting$", true))
	want := map[string][]int{
		"TestRecordedNesting":             {0, 1, 2, 3, 4, 5},
		"TestRecordedNesting/outer":       {0, 1, 2, 3},
		"TestRecordedNesting/outer/inner": {0, 1, 2},
		"TestRecordedNesting/parallel":    {0, 4, 5},
	}
	compare(t, held, want)
}

func TestTheNameOfASubtestIsTheNameTheRunPrints(t *testing.T) {
	lines := child(t, "^TestRecordedNames$", true)
	want := map[string][]int{
		"TestRecordedNames":            {0, 1, 2, 3},
		"TestRecordedNames/same":       {0},
		"TestRecordedNames/same#01":    {1},
		"TestRecordedNames/has_space":  {2},
		"TestRecordedNames/holds/part": {3},
	}
	compare(t, records(t, lines), want)
	parts := map[string][]string{}
	for _, held := range lines {
		if held.Kind == "test" {
			parts[strings.Join(held.Parts, "/")] = held.Parts
		}
	}
	if got := parts["TestRecordedNames/holds/part"]; !slices.Equal(got, []string{"TestRecordedNames", "holds/part"}) {
		t.Fatalf("the parts of TestRecordedNames/holds/part are %q, and its own name is one part", got)
	}
}

func TestACleanupIsInTheRecordAndInTheResult(t *testing.T) {
	lines := child(t, "^TestRecordedCleanup$", false)
	compare(t, records(t, lines), map[string][]int{"TestRecordedCleanup": {5, 6}})
	for _, held := range lines {
		if held.Kind == "test" && held.Result != "fail" {
			t.Fatalf("%s ends %q, and its cleanup failed it", strings.Join(held.Parts, "/"), held.Result)
		}
	}
}

func TestRunReportsWhatTheSubtestDid(t *testing.T) {
	if !rectest.Run(t, "a subtest that passes", func(t *testing.T) {}) {
		t.Error("Run reported that a subtest that passes did not")
	}
	held := records(t, child(t, "^TestRecordedFailing$", false))
	compare(t, held, map[string][]int{
		"TestRecordedFailing":        {7},
		"TestRecordedFailing/failed": {7},
	})
}

func TestASkippedTestIsRecordedAsSkipped(t *testing.T) {
	ended := map[string]string{}
	for _, held := range child(t, "^TestRecordedSkipping$", false) {
		if held.Kind == "test" {
			ended[strings.Join(held.Parts, "/")] = held.Result
		}
	}
	want := map[string]string{
		"TestRecordedSkipping":                    "fail",
		"TestRecordedSkipping/skips":              "skip",
		"TestRecordedSkipping/fails,_then_skips":  "fail",
		"TestRecordedSkipping/holds_a_skip":       "pass",
		"TestRecordedSkipping/holds_a_skip/skips": "skip",
	}
	if !maps.Equal(ended, want) {
		t.Fatalf("the tests ended %v, and want %v", ended, want)
	}
}

func TestAFuzzTargetHoldsTheSeedsItRuns(t *testing.T) {
	held := records(t, child(t, "^FuzzRecorded$", true))
	compare(t, held, map[string][]int{"FuzzRecorded": {8, 9}})
}

// A helper of another package registers the subtests of tests of many packages, as the contract
// helpers of this repository do, so a subtest's line names the package of the test around it and
// not the package of the helper it runs.
func TestASubtestNamesThePackageOfTheTestAroundIt(t *testing.T) {
	named := map[string]string{}
	for _, held := range child(t, "^TestRecordedFromAHelper$", true) {
		if held.Kind == "test" {
			named[strings.Join(held.Parts, "/")] = held.Package
		}
	}
	for name, want := range map[string]string{
		"TestRecordedFromAHelper":        "example.com/rectest",
		"TestRecordedFromAHelper/helped": "example.com/rectest",
	} {
		if named[name] != want {
			t.Errorf("%s belongs to %q, and the test belongs to %q", name, named[name], want)
		}
	}
}

// What a test asks is in its own line, with what the tests above it and below it asked, and nothing of the test beside it. A
// subtest's line holds what the test above it had asked itself when the subtest ended, as it holds what that test had run. What
// a process asks before its first test belongs to no test. Only code in the standard library can tell what a test asks, so the
// fixture calls Saw as that code would.
func TestEachTestNamesWhatItAsked(t *testing.T) {
	seen := map[string][][2]string{}
	for _, held := range childWith(t, "^(TestRecordedAsking|TestRecordedAskingBeside)$", true, "RECTEST_ASK_FIRST=1") {
		name := strings.Join(held.Parts, "/")
		if held.Kind == "unattributed" {
			name = "no test"
		}
		seen[name] = append(seen[name], held.Seen...)
	}
	want := map[string][][2]string{
		"no test":                  {{"place", "before.go:1"}},
		"TestRecordedAsking":       {{"place", "asks.go:1"}, {"place", "inner.go:1"}, {"text", ""}},
		"TestRecordedAsking/inner": {{"place", "asks.go:1"}, {"place", "inner.go:1"}, {"text", ""}},
		"TestRecordedAskingBeside": {{"place", "beside.go:1"}},
	}
	for name, list := range want {
		if got := seen[name]; !slices.Equal(got, list) {
			t.Errorf("%s asked %q, want %q", name, got, list)
		}
	}
}

func init() {
	if os.Getenv("RECTEST_ASK_FIRST") != "" {
		rechook.Saw("place", "before.go:1")
	}
}

// A subtest cannot depend on what the test above it asks once the subtest has ended.
func TestAQuestionAfterASubtestIsInTheLineOfTheTestThatAskedIt(t *testing.T) {
	want := map[string][][2]string{
		"TestRecordedAskingAfter":       {{"place", "after.go:1"}, {"place", "before.go:1"}, {"place", "inner.go:1"}},
		"TestRecordedAskingAfter/inner": {{"place", "before.go:1"}, {"place", "inner.go:1"}},
	}
	for _, held := range child(t, "^TestRecordedAskingAfter$", true) {
		if name := strings.Join(held.Parts, "/"); held.Kind == "test" && !slices.Equal(held.Seen, want[name]) {
			t.Errorf("%s asked %q, want %q", name, held.Seen, want[name])
		} else {
			delete(want, name)
		}
	}
	if len(want) != 0 {
		t.Errorf("no line for %v", want)
	}
}

func TestRecordedAskingAfter(t *testing.T) {
	if !inChild(t, true) {
		return
	}
	rectest.Start(marks, t)
	rechook.Saw("place", "before.go:1")
	rectest.Run(t, "inner", func(t *testing.T) { rechook.Saw("place", "inner.go:1") })
	rechook.Saw("place", "after.go:1")
}

// A process that writes all it ran says once how many of its tests can run beside each other, and any other process never.
func TestAProcessThatWritesAllItRanSaysHowManyTestsItRunsAtOnce(t *testing.T) {
	for _, whole := range []string{"1", ""} {
		var got []int
		for _, held := range childWith(t, "^(TestRecordedFirst|TestRecordedSecond)$", true, "LEGION_RECORD_WHOLE="+whole, "GOMAXPROCS=3") {
			if held.Kind == "limit" {
				got = append(got, held.Parallel)
			}
		}
		if want := []int{3}; whole != "" && !slices.Equal(got, want) || whole == "" && got != nil {
			t.Errorf("with LEGION_RECORD_WHOLE=%s the file says %v tests at once", whole, got)
		}
	}
}

// The first line of the marks is written when the first test ends, and that test can have moved the process.
func TestTheMarksStandWhereTheProcessStartedToLookForTheirDirectory(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "above", "marks")
	given, err := filepath.Rel(here, dir)
	if err != nil {
		t.Fatal(err)
	}
	lines := childIn(t, dir, "^TestRecordedMoving$", true, "LEGION_RECORD_RAW="+given)
	if !slices.ContainsFunc(lines, func(l line) bool { return l.Kind == "test" }) {
		t.Errorf("the marks hold no test: %+v", lines)
	}
}

func TestRecordedMoving(t *testing.T) {
	if !inChild(t, true) {
		return
	}
	if err := os.Chdir("/"); err != nil {
		t.Fatal(err)
	}
	rectest.Start(marks, t)
}

func TestRecordedAsking(t *testing.T) {
	if !inChild(t, true) {
		return
	}
	rectest.Start(marks, t)
	rechook.Saw("place", "asks.go:1")
	rechook.Saw("text", "")
	rectest.Run(t, "inner", func(t *testing.T) { rechook.Saw("place", "inner.go:1") })
}

func TestRecordedAskingBeside(t *testing.T) {
	if !inChild(t, true) {
		return
	}
	rectest.Start(marks, t)
	rechook.Saw("place", "beside.go:1")
}

// A test that calls another test as a function gives it its own name, so the called one is no unit
// that a run has. Its line names no package, which keeps its record from being whole, and what it
// ran is in the record of the test that called it.
func TestATestCalledAsAFunctionIsNoUnitOfItsOwn(t *testing.T) {
	lines := child(t, "^TestRecordedCaller$", true)
	compare(t, records(t, lines), map[string][]int{
		"TestRecordedCaller":                    {0, 3},
		"TestRecordedCaller/TestRecordedCaller": {0, 3},
	})
	for _, held := range lines {
		if held.Kind != "test" {
			continue
		}
		want := "example.com/rectest"
		if len(held.Parts) > 1 {
			want = ""
		}
		if held.Package != want {
			t.Errorf("the line of %q names the package %q, and wants %q", held.Parts, held.Package, want)
		}
	}
}

func compare(t *testing.T, held, want map[string][]int) {
	t.Helper()
	for name, ids := range want {
		got, ok := held[name]
		if !ok {
			t.Fatalf("no record of %s, and the file holds %v", name, held)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("the record of %s holds %v, and wants %v", name, got, ids)
		}
	}
	if len(held) != len(want) {
		t.Fatalf("the file holds the records %v, and wants %v", held, want)
	}
}

func TestRecordedFirst(t *testing.T) {
	rectest.Start(marks, t)
	marks.F(0)
	rectest.Run(t, "inner", func(t *testing.T) {
		marks.F(1)
	})
	markFrom(t)
}

func markFrom(t *testing.T) {
	t.Helper()
	marks.F(2)
}

func TestRecordedSecond(t *testing.T) {
	rectest.Start(marks, t)
	marks.F(3)
}

func TestRecordedCaller(t *testing.T) {
	rectest.Start(marks, t)
	marks.F(0)
	TestRecordedSecond(t)
}

func TestRecordedNesting(t *testing.T) {
	rectest.Start(marks, t)
	marks.F(0)
	rectest.Run(t, "outer", func(t *testing.T) {
		marks.F(1)
		rectest.Run(t, "inner", func(t *testing.T) {
			marks.F(2)
		})
		marks.F(3)
	})
	rectest.Run(t, "parallel", func(t *testing.T) {
		t.Parallel()
		marks.F(4)
	})
	marks.F(5)
}

func TestRecordedNames(t *testing.T) {
	rectest.Start(marks, t)
	rectest.Run(t, "same", func(t *testing.T) { marks.F(0) })
	rectest.Run(t, "same", func(t *testing.T) { marks.F(1) })
	rectest.Run(t, "has space", func(t *testing.T) { marks.F(2) })
	rectest.Run(t, "holds/part", func(t *testing.T) { marks.F(3) })
}

// inChild tells whether this is the recording child. Elsewhere the test starts a child that runs it alone and holds it to how that
// child ends, so a test that fails on purpose, or that moves its process, is no skipped one in a run of the package.
func inChild(t *testing.T, pass bool) bool {
	t.Helper()
	if !isChild() {
		child(t, "^"+t.Name()+"$", pass)
		return false
	}
	return true
}

func TestRecordedCleanup(t *testing.T) {
	if !inChild(t, false) {
		return
	}
	rectest.Start(marks, t)
	t.Cleanup(func() {
		marks.F(6)
		t.Error("a cleanup fails the test")
	})
	marks.F(5)
}

func TestRecordedFailing(t *testing.T) {
	if !inChild(t, false) {
		return
	}
	rectest.Start(marks, t)
	if rectest.Run(t, "failed", func(t *testing.T) {
		marks.F(7)
		t.Error("a subtest that fails")
	}) {
		marks.F(0)
	}
}

func TestRecordedSkipping(t *testing.T) {
	if !inChild(t, false) {
		return
	}
	rectest.Start(marks, t)
	skips := func(t *testing.T) { t.Skip("a subtest that skips itself") }
	rectest.Run(t, "skips", skips)
	rectest.Run(t, "fails, then skips", func(t *testing.T) {
		t.Error("a subtest that fails")
		skips(t)
	})
	rectest.Run(t, "holds a skip", func(t *testing.T) {
		rectest.Run(t, "skips", skips)
	})
}

func FuzzRecorded(f *testing.F) {
	rectest.Start(marks, f)
	marks.F(8)
	f.Add([]byte("seed"))
	f.Fuzz(func(t *testing.T, data []byte) {
		marks.F(9)
	})
}

// TestRecordedFromAHelper is a test whose subtest a helper of another package registers, as the
// contract helpers of this repository do.
func TestRecordedFromAHelper(t *testing.T) {
	rectest.Start(marks, t)
	rectest.Run(t, "helped", func(t *testing.T) {
		elsewhere.F(0)
	})
}
