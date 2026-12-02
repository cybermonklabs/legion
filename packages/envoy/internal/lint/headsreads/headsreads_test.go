package headsreads_test

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headsreads"
)

// deliveryPackage is the package the rule reads.
const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// recorder takes analysistest's complaints in place of a *testing.T.
type recorder struct {
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// missing is analysistest's complaint for a // want row no diagnostic matched: the row's file,
// from the tree's src, and its line.
var missing = regexp.MustCompile(`^(\S+):(\d+): no diagnostic was reported matching `)

// runTestPass runs the analyzer over package delivery of the tree at dir, and holds that the rule is
// judged in the package's test pass alone. analysistest checks each pass against the // want rows
// of its own files, so the test pass, whose files are the package's and its test files, matches
// every row, and the plain pass, which reports nothing, leaves each row of a non-test file
// unmatched once: exactly those complaints, and no other, are what a right answer gives.
func runTestPass(t *testing.T, dir string) {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, headsreads.Analyzer, deliveryPackage)
	testPasses := 0
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		test := slices.ContainsFunc(result.Pass.Files, func(file *ast.File) bool {
			return strings.HasSuffix(result.Pass.Fset.File(file.Pos()).Name(), "_test.go")
		})
		if test {
			testPasses++
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			t.Errorf("the plain pass reports %s: %s", result.Pass.Fset.Position(diagnostic.Pos), diagnostic.Message)
		}
	}
	if testPasses != 1 {
		t.Errorf("analysistest ran %d passes whose files hold a test file, want 1", testPasses)
	}

	var want []string
	source := filepath.Join(dir, "src", filepath.FromSlash(deliveryPackage))
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for index, line := range strings.Split(string(text), "\n") {
			if strings.Contains(line, "// want") {
				want = append(want, deliveryPackage+"/"+entry.Name()+":"+strconv.Itoa(index+1))
			}
		}
	}
	var got []string
	for _, complaint := range complaints.errors {
		match := missing.FindStringSubmatch(complaint)
		if match == nil {
			t.Errorf("analysistest: %s", complaint)
			continue
		}
		got = append(got, match[1]+":"+match[2])
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the rows no pass matched are %q, want each row of a non-test file once, which the plain pass alone leaves: %q", got, want)
	}
}

// The rule of the parsing part of the deleted TestEachHeadsReadOnTheResultsPathIsOneStatement: a
// type that holds an answer shape (directly, and through another such type), a function taking
// one as a parameter and a method taking one as its receiver, a field of a process-held type that
// processHolds does not name (the plant lastAnswers on Branches), a name processHolds holds that
// is no field, no type or no struct, a function and a method taking HeadAnswers that the
// registry does not name, a stale name of answeredReads and of each field of a read's row, a row
// the rule cannot read, a read whose function does not reach its statement, and an exported
// function that reaches a read's statement directly or through a helper, are reported; the
// registered reads, a shape that holds answers, a constructor that stores a statement into a
// headsStatement field, a caller that reaches a statement through its read's own function, an
// unexported helper that reaches one, an embedded field named by its type, and a test file's
// types and functions are not.
func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, analysistest.TestData())
}

// A test pass of package delivery whose test files declare no processHolds reports the absence
// at the package clause of the first file.
func TestAGoneCensusIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, filepath.Join(analysistest.TestData(), "nocensus"))
}
