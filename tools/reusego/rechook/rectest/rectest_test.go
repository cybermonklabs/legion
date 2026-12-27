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

	"github.com/sjawhar/legion/tools/reusego/rechook"
	"github.com/sjawhar/legion/tools/reusego/rechook/rectest"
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

// childIn is childWith where the file stands in dir.
func childIn(t *testing.T, dir, pattern string, pass bool, env ...string) []line {
	t.Helper()
	if rechook.Recording() {
		t.Skip("this process is the recorded child")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "-test.run="+pattern)
	run.Env = append(append(os.Environ(), "LEGION_RECORD_RAW="+dir), env...)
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

// A test that calls another test as a function gives it its own name, so the called one is no unit
// that a run has. Its line names no package, which keeps its record from being whole, and what it
// ran is in the record of the test that called it.
// What a test looks at through the os package is in its own line, with the files and variables of the tests
// above it and below it, and nothing of the test beside it. A subtest's line holds what the test above it had
// looked at itself when the subtest ended, as it holds what that test had run. What a process looks at before its first test
// belongs to no test. Saw is called by the test logger of the standard library, which only code compiled into
// the standard library can hand over, so the fixture calls it as that logger would.
func TestEachTestNamesWhatItLookedAtOutsideTheProcess(t *testing.T) {
	seen := map[string][][2]string{}
	for _, held := range childWith(t, "^(TestRecordedLooking|TestRecordedLookingBeside)$", true, "RECTEST_LOOK_FIRST=1") {
		name := strings.Join(held.Parts, "/")
		if held.Kind == "unattributed" {
			name = "no test"
		}
		seen[name] = append(seen[name], held.Seen...)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][][2]string{
		"no test":                   {{"getenv", "BEFORE_ANY_TEST"}},
		"TestRecordedLooking":       {{"getenv", "LOOKED_AT"}, {"open", here + "/inner.txt"}, {"stat", "/absolute"}},
		"TestRecordedLooking/inner": {{"getenv", "LOOKED_AT"}, {"open", here + "/inner.txt"}, {"stat", "/absolute"}},
		"TestRecordedLookingBeside": {{"getenv", "BESIDE"}},
	}
	for name, list := range want {
		if got := seen[name]; !slices.Equal(got, list) {
			t.Errorf("%s saw %q, want %q", name, got, list)
		}
	}
}

func init() {
	if os.Getenv("RECTEST_LOOK_FIRST") != "" {
		rechook.Saw("getenv", "BEFORE_ANY_TEST")
	}
	for _, name := range strings.Fields(os.Getenv("RECTEST_LOOK_AT")) {
		rechook.Saw("open", name)
	}
}

// A subtest cannot depend on what the test above it looks at once the subtest has ended.
func TestALookAfterASubtestIsInTheLineOfTheTestThatMadeIt(t *testing.T) {
	want := map[string][][2]string{
		"TestRecordedLookingAfter":       {{"getenv", "AFTER"}, {"getenv", "BEFORE"}, {"getenv", "INNER"}},
		"TestRecordedLookingAfter/inner": {{"getenv", "BEFORE"}, {"getenv", "INNER"}},
	}
	for _, held := range child(t, "^TestRecordedLookingAfter$", true) {
		if name := strings.Join(held.Parts, "/"); held.Kind == "test" && !slices.Equal(held.Seen, want[name]) {
			t.Errorf("%s saw %q, want %q", name, held.Seen, want[name])
		} else {
			delete(want, name)
		}
	}
	if len(want) != 0 {
		t.Errorf("no line for %v", want)
	}
}

func TestRecordedLookingAfter(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	rechook.Saw("getenv", "BEFORE")
	rectest.Run(t, "inner", func(t *testing.T) { rechook.Saw("getenv", "INNER") })
	rechook.Saw("getenv", "AFTER")
}

// A relative path can be meant from a directory that the process has left, as one of an os.Root is.
func TestARelativeLookIsNamedFromEachDirectoryTheProcessWasIn(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"stat", "/etc/hosts"}, {"stat", here + "/etc/hosts"}, {"stat", here + "/first"}}
	slices.SortFunc(want, func(a, b [2]string) int { return strings.Compare(a[1], b[1]) })
	for _, held := range child(t, "^TestRecordedLookingFromElsewhere$", true) {
		if held.Kind == "test" && !slices.Equal(held.Seen, want) {
			t.Errorf("the test saw %q, want %q", held.Seen, want)
		}
	}
}

func TestRecordedLookingFromElsewhere(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	rechook.Saw("stat", "first")
	t.Chdir("/")
	rechook.Moved("/")
	rechook.Saw("stat", "etc/hosts")
}

// The hook writes its file while it holds a lock, and a look at that file that went into the file would wait
// for the same lock. It knows its own files by their directory, also where that is given as a relative path.
// A test that looks there made a look like any other.
func TestTheHooksOwnFilesAreLeftOutHoweverTheirDirectoryIsNamed(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range []string{"absolute", "relative", "with a dot in it"} {
		t.Run(form, func(t *testing.T) {
			parent := t.TempDir()
			dir, given := filepath.Join(parent, "marks"), filepath.Join(parent, "marks")
			switch form {
			case "relative":
				if given, err = filepath.Rel(here, dir); err != nil {
					t.Fatal(err)
				}
			case "with a dot in it":
				given = parent + "/./marks"
			}
			other, beside := filepath.Join(parent, "other"), dir+"/../beside"
			var unheld, held [][2]string
			for _, l := range childIn(t, dir, "^TestRecordedLookingAtTheMarks$", true, "LEGION_RECORD_RAW="+given,
				"RECTEST_LOOK_AT="+strings.Join([]string{dir, dir + "/1.jsonl", parent, other, beside}, " "), "RECTEST_MARKS="+dir) {
				if l.Kind == "unattributed" {
					unheld = append(unheld, l.Seen...)
				} else {
					held = append(held, l.Seen...)
				}
			}
			slices.SortFunc(unheld, func(a, b [2]string) int { return strings.Compare(a[1], b[1]) })
			if want := [][2]string{{"open", beside}, {"open", other}}; !slices.Equal(unheld, want) {
				t.Errorf("no test saw %q, want %q", unheld, want)
			}
			if want := [][2]string{{"open", dir + "/data.txt"}}; !slices.Equal(held, want) {
				t.Errorf("the test saw %q, want %q", held, want)
			}
		})
	}
}

func TestRecordedLookingAtTheMarks(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	rechook.Saw("open", os.Getenv("RECTEST_MARKS")+"/data.txt")
}

func TestRecordedLooking(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	rechook.Saw("getenv", "LOOKED_AT")
	rechook.Saw("stat", "/absolute")
	rectest.Run(t, "inner", func(t *testing.T) { rechook.Saw("open", "inner.txt") })
}

func TestRecordedLookingBeside(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	rechook.Saw("getenv", "BESIDE")
}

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

func childOnly(t *testing.T) {
	t.Helper()
	if !rechook.Recording() {
		t.Skip("this test fails on purpose, and only the child that records reads it")
	}
}

func TestRecordedCleanup(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	t.Cleanup(func() {
		marks.F(6)
		t.Error("a cleanup fails the test")
	})
	marks.F(5)
}

func TestRecordedFailing(t *testing.T) {
	childOnly(t)
	rectest.Start(marks, t)
	if rectest.Run(t, "failed", func(t *testing.T) {
		marks.F(7)
		t.Error("a subtest that fails")
	}) {
		marks.F(0)
	}
}

func TestRecordedSkipping(t *testing.T) {
	childOnly(t)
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
