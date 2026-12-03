package testsleep

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// analyzer is the rule over the testdata's census: its list, testdata/sleeps.txt, in place of the
// embedded one, and helperPackages in place of HelperPackages.
func analyzer(t *testing.T, helperPackages map[string]string) *analysis.Analyzer {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "sleeps.txt"))
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := parseList(string(text))
	if err != nil {
		t.Fatalf("testdata/sleeps.txt: %v", err)
	}
	return newAnalyzer(Census{Allowed: allowed, HelperPackages: helperPackages})
}

// unexpected is analysistest's complaint for a diagnostic no // want row matched: the
// diagnostic's file, from the tree's src, its line and its column. A diagnostic in a file the build
// leaves out is one, since analysistest reads no // want row of such a file.
var unexpected = regexp.MustCompile(`^(\S+):\d+:\d+: unexpected diagnostic: testsleep: `)

// diagnostics runs the analyzer under a recorder over the packages of the tree at dir that pattern
// names, and answers each diagnostic of each pass as "<package id> <file relative to the module
// directory>:<line>: <message>", sorted, with each file named by a diagnostic counted once per
// distinct position. It fails the test on any complaint of analysistest but an unexpected
// diagnostic: the tree holds no // want row.
func diagnostics(t *testing.T, dir, pattern string) (found []string, counts map[string]int) {
	t.Helper()
	moduleDir := filepath.Join(dir, "src", filepath.FromSlash(module))
	var complaints linttest.Recorder
	results := analysistest.Run(&complaints, dir, analyzer(t, nil), pattern)
	for _, complaint := range complaints.Complaints {
		if !unexpected.MatchString(complaint) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	counts = map[string]int{}
	positions := map[string]bool{}
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			position := result.Pass.Fset.Position(diagnostic.Pos)
			file, err := filepath.Rel(moduleDir, position.Filename)
			if err != nil {
				t.Fatal(err)
			}
			file = filepath.ToSlash(file)
			found = append(found, fmt.Sprintf("%s %s:%d: %s", result.Action.Package.ID, file, position.Line, diagnostic.Message))
			if key := position.String(); !positions[key] {
				positions[key] = true
				counts[file]++
			}
		}
	}
	slices.Sort(found)
	return found, counts
}

// Each form of a sleep in a server test file the list does not name is reported: time.Sleep,
// testwait.Pause, a receive from time.After or time.Tick as a statement (parenthesized too, and
// assigned to blanks), a deferred, a started and a parenthesized call, one in a function literal,
// a reference that takes time.Sleep or testwait.Pause as a value (assigned, a composite literal's
// field, a call's argument), one through an aliased and one through a dot import, one of an
// external test package (of internal/dispatch/sleeps and of cmd/dispatch, a root itself), one of
// cmd/dispatch, and one of a non-test file of a test helper package (sleeps/sleepstest). A listed
// file over its count is reported at each sleep past the count, naming both numbers; a listed file
// under its count is not, nor are a select case on time.After or time.Tick, testwait.Span, a
// receive whose value is used, a call of time.After that receives nothing, a method named Sleep,
// called or taken as a value, a call through a function value, the server's own non-test files,
// internal/testwait itself, and cmd/dispatch-seed, a directory beside cmd/dispatch.
func TestEachSleepPastTheListIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), analyzer(t, nil),
		module+"/internal/dispatch/sleeps/...",
		module+"/cmd/dispatch",
		module+"/cmd/dispatch-seed",
		module+"/internal/testwait")
}

// A sleep in a file the build leaves out (//go:build race, which no linux tag set of CI selects)
// is reported from the file's syntax: an internal test file, a helper's non-test file and an
// external test file, each in the passes of racedtest's own package (go vet runs one of them, the
// test variant, and gives the external test package's pass no file the build leaves out), and
// none in racedtest_test's pass.
func TestASleepInAFileTheBuildLeavesOutIsReported(t *testing.T) {
	t.Parallel()
	const (
		plain   = module + "/internal/dispatch/racedtest"
		variant = plain + " [" + plain + ".test]"
		dir     = "internal/dispatch/racedtest/"
		message = " sleeps (%s), and sleeps.txt does not list the file: " + remedy
	)
	var want []string
	for _, id := range []string{plain, variant} {
		want = append(want,
			id+" "+dir+"race_test.go:14: testsleep: "+dir+"race_test.go"+fmt.Sprintf(message, "time.Sleep"),
			id+" "+dir+"racedtest_race.go:9: testsleep: "+dir+"racedtest_race.go"+fmt.Sprintf(message, "time.Sleep"),
			id+" "+dir+"race_external_test.go:11: testsleep: "+dir+"race_external_test.go"+fmt.Sprintf(message, "<-time.After"))
	}
	slices.Sort(want)
	got, _ := diagnostics(t, analysistest.TestData(), plain)
	if !slices.Equal(got, want) {
		t.Errorf("the diagnostics are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The generator's count of each file (Count, the analyzer's definition applied to syntax, as
// sleeplist writes sleeps.txt) and the analyzer's (each sleep it reports in a file the list does
// not name, the files the build leaves out among them) are the same, over one package that holds
// each form of a sleep and each form the rule allows, a function value taken through a dot import
// beside a field, a method and a key of the same name among them. Neither counts a file go builds
// in no package of the module: one under testdata, one whose name starts with _, one of a nested
// module.
func TestTheGeneratorAndTheAnalyzerCountTheSameSleeps(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(analysistest.TestData(), "counted")
	want := map[string]int{
		"internal/dispatch/clocktest/clocktest.go":      4,
		"internal/dispatch/clocktest/clocktest_race.go": 3,
		"internal/dispatch/clocktest/clocktest_test.go": 4,
		"internal/dispatch/clocktest/dot_test.go":       4,
		"internal/dispatch/clocktest/external_test.go":  3,
		"internal/dispatch/clocktest/race_test.go":      1,
	}
	generated, err := Count(filepath.Join(dir, "src", filepath.FromSlash(module)))
	if err != nil {
		t.Fatal(err)
	}
	_, analyzed := diagnostics(t, dir, module+"/internal/dispatch/clocktest")
	if !maps.Equal(generated, want) {
		t.Errorf("the generator counts %v, want %v", generated, want)
	}
	if !maps.Equal(analyzed, want) {
		t.Errorf("the analyzer counts %v, want %v", analyzed, want)
	}
}

// A non-test file of a package the census's HelperPackages names is read as a test helper's.
func TestAPackageHelperPackagesNamesIsReadAsAHelper(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "census"),
		analyzer(t, map[string]string{"internal/dispatch/fixtures": "the testdata's stand-in helper"}),
		module+"/internal/dispatch/fixtures")
}

// A list line that is not "<path> <count>", with a clean path of a .go file under a root and a
// count of 1 or more, or that names a file again or out of order, is refused with its number, as
// the module's analyzer refuses the embedded list; comments and empty lines are skipped.
func TestAMalformedListLineIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text string
		line int
	}{
		{"internal/dispatch/a_test.go\n", 1},
		{"# a comment\n\ninternal/dispatch/a_test.go two\n", 3},
		{"internal/dispatch/a_test.go 0\n", 1},
		{"internal/dispatch/a_test.go -1\n", 1},
		{"internal/dispatch/a_test.go +1\n", 1},
		{"internal/dispatch/a_test.go 01\n", 1},
		{"internal/dispatch/a_test.go 1 2\n", 1},
		{"internal/dispatch/a_test.go  1\n", 1},
		{"internal/dispatch/a_test.go\t1\n", 1},
		{" internal/dispatch/a_test.go 1\n", 1},
		{"internal/dispatch/a_test.go 1 \n", 1},
		{"/internal/dispatch/a_test.go 1\n", 1},
		{"packages/envoy/internal/dispatch/a_test.go 1\n", 1},
		{"cmd/dispatch-seed/a_test.go 1\n", 1},
		{"internal/dispatch/x/testdata/a_test.go 1\n", 1},
		{"internal/dispatch/../dispatch/a_test.go 1\n", 1},
		{"internal/dispatch/a_test.txt 1\n", 1},
		{"internal/dispatch/b_test.go 1\ninternal/dispatch/a_test.go 1\n", 2},
		{"internal/dispatch/a_test.go 1\ninternal/dispatch/a_test.go 2\n", 2},
	} {
		_, err := parseList(row.text)
		if err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("line %d: ", row.line)) {
			t.Errorf("parseList(%q) = %v, want an error that names line %d", row.text, err, row.line)
		}
	}
	parsed, err := parseList("# a comment\n\ncmd/dispatch/main_test.go 7\ninternal/dispatch/store/storetest/storetest.go 2\n")
	if want := map[string]int{"cmd/dispatch/main_test.go": 7, "internal/dispatch/store/storetest/storetest.go": 2}; err != nil || !maps.Equal(parsed, want) {
		t.Errorf("parseList of a well-formed list = %v, %v; want %v", parsed, err, want)
	}
}
