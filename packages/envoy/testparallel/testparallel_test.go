package testparallel

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// plantedTests is the planted package's main test file: a test of each shape the rule tells
// apart, and three functions that are not tests: Testimony and TestMain, which go test does not
// run as tests, and TestWithAResult, whose signature go test refuses to build (a test function
// returns nothing), and which this file holds only for the check to pass over. Each test whose name
// has Keeps in it keeps the rule, and each whose name has Breaks in it breaks it.
const plantedTests = `package planted

import "testing"

var other *testing.T

func TestPlantedKeepsParallel(t *testing.T) {
	t.Parallel()
}

func TestPlantedKeepsParenthesizedParallel(t *testing.T) {
	(t).Parallel()
}

func TestPlantedKeepsSayingWhyNot(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process.
	t.Setenv("LEGION_TEST_FIXTURE_VARIABLE", "1")
}

func TestPlantedKeepsSayingWhyNotWithAParallelSubtest(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process.
	t.Run("sub", func(t *testing.T) { t.Parallel() })
}

func TestPlantedBreaksForgettingBoth(t *testing.T) {
	_ = t.TempDir()
}

func TestPlantedBreaksCallingParallelLate(t *testing.T) {
	dir := t.TempDir()
	t.Parallel()
	_ = dir
}

func TestPlantedBreaksCallingAnotherTestsParallel(t *testing.T) {
	other.Parallel()
}

func TestPlantedBreaksDeferringParallel(t *testing.T) {
	defer t.Parallel()
}

func TestPlantedBreaksCallingParallelInASubtestOnly(t *testing.T) {
	t.Run("sub", func(t *testing.T) { t.Parallel() })
}

func TestPlantedBreaksGivingNoReason(t *testing.T) {
	// Not parallel:
	_ = t.TempDir()
}

func TestPlantedBreaksGivingItsReasonOnTheNextLine(t *testing.T) {
	// Not parallel:
	// it sets an environment variable of the whole process.
	_ = t.TempDir()
}

func TestPlantedBreaksGivingItsReasonAfterAnEmptyCommentLine(t *testing.T) {
	//
	// Not parallel: it sets an environment variable of the whole process.
	_ = t.TempDir()
}

func TestPlantedBreaksSayingWhyNotAfterAStatement(t *testing.T) {
	_ = t.TempDir()
	// Not parallel: it sets an environment variable of the whole process.
}

func TestPlantedBreaksSayingWhyNotAfterAnotherComment(t *testing.T) {
	// A comment about the test.

	// Not parallel: it sets an environment variable of the whole process.
	_ = t.TempDir()
}

// Not parallel: above the test, which is no line of its body.
func TestPlantedBreaksSayingWhyNotAboveItself(t *testing.T) {
	_ = t.TempDir()
}

func TestPlantedBreaksSayingWhyNotAndCallingParallel(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel all the same.
	t.Parallel()
}

func TestPlantedBreaksSayingWhyNotAndCallingParallelSecond(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel after another statement.
	_ = t.TempDir()
	t.Parallel()
}

func TestPlantedBreaksSayingWhyNotAndCallingParallelInAClosure(t *testing.T) {
	// Not parallel: it says so, and a closure over t calls t.Parallel.
	func() { t.Parallel() }()
}

func TestPlantedBreaksSayingWhyNotAndCallingParallelThroughAMethodValue(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel through a method value.
	p := t.Parallel
	p()
}

func TestPlantedBreaksWithAnUnnamedParameter(*testing.T) {}

func TestPlantedBreaksEmpty(t *testing.T) {}

func Testimony(t *testing.T) {}

func TestWithAResult(t *testing.T) int { return 0 }

func TestMain(m *testing.M) {}
`

const citedTests = `package planted

import "testing"

func TestPlantedBreaksCitingAFilesLine(t *testing.T) {
	// Not parallel: it reads the default logger back (slog.SetDefault at logtest.go:36).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingALineOnItsSecondLine(t *testing.T) {
	// Not parallel: it reads the default logger back (logtest.SetDefault,
	// slog.SetDefault at logtest.go:36).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingABareLine(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (the check at :85).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingALineInWords(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (the check on line 85).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingLinesInWords(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (the checks on lines 85-90).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingALineAcrossTwoLines(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (the check on line
	// 85).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingALineAfterATab(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (the check on line	85).
	_ = t.TempDir()
}

func TestPlantedBreaksCitingAFilesLineByAnchor(t *testing.T) {
	// Not parallel: it reads the default logger back (slog.SetDefault at logtest.go#L36).
	_ = t.TempDir()
}

func TestPlantedKeepsAnAddressAndATimeUnderItsMarker(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process.
	// The stand-in listens on 127.0.0.1:1, which nothing serves, from 10:30 on.
	t.Setenv("LEGION_TEST_FIXTURE_VARIABLE", "1")
}
`

// splitTests is a test file of the planted package whose one test runs itself again alone, as an
// internal/alonetest test does. Its marker gives the reason of the run alone, and the branch of
// the run that starts it calls t.Parallel(): that breaks the rule, since the comment says the
// opposite of what the test does, and a guard around the call is no exemption. Its neighbour
// keeps the rule by waiting in both runs under one marker, as cmd/listener's two such tests do.
const splitTests = `package planted

import (
	"os"
	"testing"
)

func TestPlantedBreaksSplittingItsRunAloneAndCallingParallel(t *testing.T) {
	// Not parallel: its run alone counts allocations with testing.AllocsPerRun.
	if os.Getenv("PLANTED_RUN_ALONE") == "" {
		t.Parallel()
		return
	}
	_ = t.TempDir()
}

func TestPlantedKeepsSplittingItsRunAlone(t *testing.T) {
	// Not parallel: its run alone counts allocations with testing.AllocsPerRun.
	if os.Getenv("PLANTED_RUN_ALONE") == "" {
		return
	}
	_ = t.TempDir()
}
`

// plantedPackage is a package holding plantedTests, citedTests and splitTests; two test files that import
// testing under another name and with a dot, each with a test that breaks the rule; a test of its
// external test package that breaks it; and a test behind a build tag this build does not set,
// which breaks it too and is read all the same, since a tagged test runs in some lane.
func plantedPackage(t *testing.T) string {
	t.Helper()
	return plant(t, map[string]string{
		"planted.go":      "package planted\n",
		"planted_test.go": plantedTests,
		"cited_test.go":   citedTests,
		"split_test.go":   splitTests,
		"aliased_test.go": "package planted\n\nimport tst \"testing\"\n\nfunc TestPlantedKeepsAliasedParallel(t *tst.T) {\n\tt.Parallel()\n}\n\nfunc TestPlantedBreaksAliased(t *tst.T) {}\n",
		"dotted_test.go":  "package planted\n\nimport . \"testing\"\n\nfunc TestPlantedBreaksDotted(t *T) {}\n",
		"outside_test.go": "package planted_test\n\nimport \"testing\"\n\nfunc TestPlantedBreaksOutside(t *testing.T) {\n\t_ = t.Name()\n}\n",
		"e2e_test.go":     "//go:build e2e\n\npackage planted\n\nimport \"testing\"\n\nfunc TestPlantedBreaksBehindATag(t *testing.T) {\n\t_ = t.Name()\n}\n",
	})
}

func plant(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("plant %s: %v", name, err)
		}
	}
	return dir
}

type failures struct {
	testing.TB
	reported []string
}

func (f *failures) Errorf(format string, args ...any) {
	f.reported = append(f.reported, fmt.Sprintf(format, args...))
}

// serialTests reads every test of every build, as go test finds one: in the package's own test
// files, whichever way a file imported testing, and in its external test package's. It names
// exactly those that break the rule, each where it is declared: one that forgets both, one that
// calls t.Parallel() after another statement, on another test's *testing.T, in a defer or in a
// subtest alone, one whose comment gives no reason on its first line (on the next line, or under
// an empty `//`), is not the body's first comment or is above the test, one that says it is not
// parallel and calls t.Parallel() all the same (first, after another statement, in a closure over
// its t, or through the method value t.Parallel), one whose parameter has no name, an empty one,
// one behind a build tag the build does not set, and one whose reason names a line (a file's, on
// its first line or its second, a bare one, or one in words, on one line or across two, singular
// or plural, after a tab). A test that says it is not parallel and runs a subtest in parallel
// keeps the rule, and so do one whose marker is followed by a comment holding an address's port
// and a time of day, and one that runs itself again alone and waits in both runs. A test that
// says it is not parallel and calls t.Parallel() in the branch of an if breaks it, since a guard
// is no exemption. It lists the tests that keep the rule by running alone, each with its reason.
// A function that is not a test is not counted.
func TestSerialTestsNamesEachTestThatBreaksTheRule(t *testing.T) {
	t.Parallel()
	read, broken, marked, err := serialTests(plantedPackage(t))
	if err != nil {
		t.Fatalf("serialTests: %v", err)
	}
	var named []string
	for _, b := range broken {
		named = append(named, b.file+":"+strconv.Itoa(b.line)+" "+b.name)
	}
	want := []string{
		"aliased_test.go:9 TestPlantedBreaksAliased",
		"cited_test.go:5 TestPlantedBreaksCitingAFilesLine",
		"cited_test.go:10 TestPlantedBreaksCitingALineOnItsSecondLine",
		"cited_test.go:16 TestPlantedBreaksCitingABareLine",
		"cited_test.go:21 TestPlantedBreaksCitingALineInWords",
		"cited_test.go:26 TestPlantedBreaksCitingLinesInWords",
		"cited_test.go:31 TestPlantedBreaksCitingALineAcrossTwoLines",
		"cited_test.go:37 TestPlantedBreaksCitingALineAfterATab",
		"cited_test.go:42 TestPlantedBreaksCitingAFilesLineByAnchor",
		"dotted_test.go:5 TestPlantedBreaksDotted",
		"e2e_test.go:7 TestPlantedBreaksBehindATag",
		"outside_test.go:5 TestPlantedBreaksOutside",
		"planted_test.go:25 TestPlantedBreaksForgettingBoth",
		"planted_test.go:29 TestPlantedBreaksCallingParallelLate",
		"planted_test.go:35 TestPlantedBreaksCallingAnotherTestsParallel",
		"planted_test.go:39 TestPlantedBreaksDeferringParallel",
		"planted_test.go:43 TestPlantedBreaksCallingParallelInASubtestOnly",
		"planted_test.go:47 TestPlantedBreaksGivingNoReason",
		"planted_test.go:52 TestPlantedBreaksGivingItsReasonOnTheNextLine",
		"planted_test.go:58 TestPlantedBreaksGivingItsReasonAfterAnEmptyCommentLine",
		"planted_test.go:64 TestPlantedBreaksSayingWhyNotAfterAStatement",
		"planted_test.go:69 TestPlantedBreaksSayingWhyNotAfterAnotherComment",
		"planted_test.go:77 TestPlantedBreaksSayingWhyNotAboveItself",
		"planted_test.go:81 TestPlantedBreaksSayingWhyNotAndCallingParallel",
		"planted_test.go:86 TestPlantedBreaksSayingWhyNotAndCallingParallelSecond",
		"planted_test.go:92 TestPlantedBreaksSayingWhyNotAndCallingParallelInAClosure",
		"planted_test.go:97 TestPlantedBreaksSayingWhyNotAndCallingParallelThroughAMethodValue",
		"planted_test.go:103 TestPlantedBreaksWithAnUnnamedParameter",
		"planted_test.go:105 TestPlantedBreaksEmpty",
		"split_test.go:8 TestPlantedBreaksSplittingItsRunAloneAndCallingParallel",
	}
	if read != 37 || !slices.Equal(named, want) {
		t.Fatalf("serialTests read %d tests and named\n\t%s\nwant 37 tests read and\n\t%s", read, strings.Join(named, "\n\t"), strings.Join(want, "\n\t"))
	}
	for _, b := range broken {
		want := forgetsBoth
		switch {
		case strings.HasPrefix(b.name, "TestPlantedBreaksSayingWhyNotAndCallingParallel"),
			b.name == "TestPlantedBreaksSplittingItsRunAloneAndCallingParallel":
			want = contradicted
		case strings.HasPrefix(b.name, "TestPlantedBreaksCiting"):
			if !strings.HasPrefix(b.note, citesALine) {
				t.Errorf("%s breaks the rule because %q, want a note that opens %q", b.name, b.note, citesALine)
			}
			continue
		}
		if b.note != want {
			t.Errorf("%s breaks the rule because %q, want %q", b.name, b.note, want)
		}
	}
	var alone []string
	for _, b := range marked {
		alone = append(alone, b.at()+" "+b.note)
	}
	wantAlone := []string{
		"cited_test.go:47 TestPlantedKeepsAnAddressAndATimeUnderItsMarker it sets an environment variable of the whole process.",
		"planted_test.go:15 TestPlantedKeepsSayingWhyNot it sets an environment variable of the whole process.",
		"planted_test.go:20 TestPlantedKeepsSayingWhyNotWithAParallelSubtest it sets an environment variable of the whole process.",
		"split_test.go:17 TestPlantedKeepsSplittingItsRunAlone its run alone counts allocations with testing.AllocsPerRun.",
	}
	if !slices.Equal(alone, wantAlone) {
		t.Errorf("serialTests listed the tests that run alone as\n\t%s\nwant\n\t%s", strings.Join(alone, "\n\t"), strings.Join(wantAlone, "\n\t"))
	}
}

// Require fails the test that runs it, naming each test serialTests names; it fails a package
// with no test at all, which a check that read nothing would otherwise pass, a directory that is
// not there and a test file it cannot parse; and it passes a package whose every test keeps the
// rule.
func TestRequireFailsOnATestThatBreaksTheRuleAndOnWhatItCannotRead(t *testing.T) {
	t.Parallel()
	broken := &failures{TB: t}
	Require(broken, plantedPackage(t))
	if len(broken.reported) != 1 {
		t.Fatalf("Require on the planted package reported %q, want one failure", broken.reported)
	}
	for _, name := range []string{"TestPlantedBreaksForgettingBoth", "TestPlantedBreaksAliased", "TestPlantedBreaksOutside", "TestPlantedBreaksSayingWhyNotAndCallingParallel", "TestPlantedBreaksCitingAFilesLine", "TestPlantedBreaksBehindATag"} {
		if !strings.Contains(broken.reported[0], name) {
			t.Errorf("Require's failure on the planted package does not name %s:\n%s", name, broken.reported[0])
		}
	}
	if strings.Contains(broken.reported[0], "Keeps") {
		t.Errorf("Require's failure names a test that keeps the rule:\n%s", broken.reported[0])
	}

	for _, tc := range []struct {
		name, dir, want string
	}{
		{name: "a package with no test", dir: plant(t, map[string]string{"none.go": "package none\n"}), want: "read no test"},
		{name: "a directory that is not there", dir: filepath.Join(t.TempDir(), "gone"), want: "read the tests of"},
		{name: "a test file that does not parse", dir: plant(t, map[string]string{
			"bad.go":      "package bad\n",
			"bad_test.go": "package bad\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) { ??? }\n",
		}), want: "read the tests of"},
	} {
		unread := &failures{TB: t}
		Require(unread, tc.dir)
		if len(unread.reported) != 1 || !strings.Contains(unread.reported[0], tc.want) {
			t.Errorf("Require on %s reported %q, want one failure saying %q", tc.name, unread.reported, tc.want)
		}
	}

	kept := &failures{TB: t}
	Require(kept, plant(t, map[string]string{
		"kept.go":      "package kept\n",
		"kept_test.go": "package kept\n\nimport \"testing\"\n\nfunc TestKept(t *testing.T) {\n\tt.Parallel()\n}\n",
	}))
	if len(kept.reported) != 0 {
		t.Errorf("Require on a package whose one test calls t.Parallel() first reported %q, want nothing", kept.reported)
	}
}

// keptTagged is a test file behind the twobuild tag alone whose one test keeps the rule.
const keptTagged = "//go:build twobuild\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTaggedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n"

// RequireTag reads the test files whose constraint is the tag alone, a disjunction of bare tags
// that holds it, or the tag beside testhooks (`<tag> && testhooks`), whatever their names and
// whatever comment comes before the constraint, and no other file: it names each test of those
// files that breaks the rule, and none of an untagged file, of a file of another tag or of a file
// of a tag that holds the tag's name in a longer one. It fails a package with a file that names the
// tag in any other shape (another conjunction, testhooks first, a negation, a parenthesised form, a
// disjunction with such a term), naming that file and reading none of its tests; it fails a
// package whose files of the tag hold no test, and a directory that is not there; and it passes a
// package whose every test of the tag keeps the rule, whatever the tests of its other files do.
func TestRequireTagReadsTheFilesOfItsTagAlone(t *testing.T) {
	t.Parallel()
	broken := &failures{TB: t}
	RequireTag(broken, plant(t, map[string]string{
		"twobuild_rows_test.go":           "//go:build twobuild\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTaggedBreaksForgettingBoth(t *testing.T) {}\n\nfunc TestTaggedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n",
		"twobuild_rows_testhooks_test.go": "//go:build twobuild && testhooks\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTaggedHookBreaks(t *testing.T) {}\n",
		"other_test.go":                   "// other_test.go\n//go:build twobuild\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTaggedBreaksInAFileNamedOtherwise(t *testing.T) {\n\t_ = t.Name()\n}\n",
		"plain_test.go":                   "package tagged\n\nimport \"testing\"\n\nfunc TestUntaggedSerial(t *testing.T) {}\n",
		"memory_test.go":                  "//go:build memory\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestMemorySerial(t *testing.T) {}\n",
		"twobuilds_test.go":               "//go:build twobuilds\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestLongerTagSerial(t *testing.T) {}\n",
	}), "twobuild")
	if len(broken.reported) != 1 {
		t.Fatalf("RequireTag on a package with serial tests in and out of the tag reported %q, want one failure", broken.reported)
	}
	for _, want := range []string{"3 of the 4 tests", "twobuild_rows_test.go:7 TestTaggedBreaksForgettingBoth", "other_test.go:8 TestTaggedBreaksInAFileNamedOtherwise", "twobuild_rows_testhooks_test.go:7 TestTaggedHookBreaks"} {
		if !strings.Contains(broken.reported[0], want) {
			t.Errorf("RequireTag's failure does not say %q:\n%s", want, broken.reported[0])
		}
	}
	for _, unread := range []string{"Keeps", "TestUntaggedSerial", "TestMemorySerial", "TestLongerTagSerial"} {
		if strings.Contains(broken.reported[0], unread) {
			t.Errorf("RequireTag's failure names %s, which is outside the tag or keeps the rule:\n%s", unread, broken.reported[0])
		}
	}

	for _, shape := range []string{"twobuild && linux", "testhooks && twobuild", "!twobuild", "(twobuild)", "twobuild || !e2e", "(twobuild || e2e) && linux"} {
		misshapen := &failures{TB: t}
		RequireTag(misshapen, plant(t, map[string]string{
			"twobuild_test.go": keptTagged,
			"shaped_test.go":   "//go:build " + shape + "\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestShapedSerial(t *testing.T) {}\n",
		}), "twobuild")
		if len(misshapen.reported) != 1 || !strings.Contains(misshapen.reported[0], "shaped_test.go") || strings.Contains(misshapen.reported[0], "TestShapedSerial") {
			t.Errorf("RequireTag on a package with a file under //go:build %s reported %q, want one failure naming shaped_test.go and none of its tests", shape, misshapen.reported)
		}
	}

	for _, shape := range []string{"twobuild || e2e", "e2e||twobuild"} {
		shared := &failures{TB: t}
		RequireTag(shared, plant(t, map[string]string{
			"twobuild_test.go": keptTagged,
			"shared_test.go":   "//go:build " + shape + "\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestSharedSerial(t *testing.T) {}\n",
		}), "twobuild")
		if len(shared.reported) != 1 || !strings.Contains(shared.reported[0], "shared_test.go:7 TestSharedSerial") || strings.Contains(shared.reported[0], "constraint other than") {
			t.Errorf("RequireTag on a package with a serial test under //go:build %s reported %q, want one failure naming TestSharedSerial, read as a test of the tag", shape, shared.reported)
		}
	}

	for _, tc := range []struct {
		name, dir, want string
	}{
		{name: "a package whose files of the tag hold no test", dir: plant(t, map[string]string{
			"twobuild_test.go": "//go:build twobuild\n\npackage tagged\n\nfunc helper() {}\n",
			"plain_test.go":    "package tagged\n\nimport \"testing\"\n\nfunc TestUntaggedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n",
		}), want: "read no test"},
		{name: "a directory that is not there", dir: filepath.Join(t.TempDir(), "gone"), want: "read the tests of"},
	} {
		unread := &failures{TB: t}
		RequireTag(unread, tc.dir, "twobuild")
		if len(unread.reported) != 1 || !strings.Contains(unread.reported[0], tc.want) {
			t.Errorf("RequireTag on %s reported %q, want one failure saying %q", tc.name, unread.reported, tc.want)
		}
	}

	kept := &failures{TB: t}
	RequireTag(kept, plant(t, map[string]string{
		"twobuild_test.go": "//go:build twobuild\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTaggedKeepsParallel(t *testing.T) {\n\tt.Parallel()\n}\n\nfunc TestTaggedKeepsSayingWhyNot(t *testing.T) {\n\t// Not parallel: it sets an environment variable of the whole process.\n\tt.Setenv(\"TAGGED\", \"1\")\n}\n",
		"plain_test.go":    "package tagged\n\nimport \"testing\"\n\nfunc TestUntaggedSerial(t *testing.T) {}\n",
	}), "twobuild")
	if len(kept.reported) != 0 {
		t.Errorf("RequireTag on a package whose every test of the tag keeps the rule reported %q, want nothing", kept.reported)
	}
}
