package storereads_test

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

	"github.com/sjawhar/envoy/internal/lint/storereads"
)

// refsPackage is the package the rule reads.
const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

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

// runTestPass runs the analyzer over package refs of the tree at dir, and holds that the rule is
// judged in the package's test pass alone. analysistest checks each pass against the // want rows
// of its own files, so the test pass, whose files are the package's and its test files, matches
// every row, and the plain pass, which reports nothing, leaves each row of a non-test file
// unmatched once: exactly those complaints, and no other, are what a right answer gives.
func runTestPass(t *testing.T, dir string) {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, storereads.Analyzer, refsPackage)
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
	source := filepath.Join(dir, "src", filepath.FromSlash(refsPackage))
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
				want = append(want, refsPackage+"/"+entry.Name()+":"+strconv.Itoa(index+1))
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

// The source half of the deleted subtest "reads/source" of
// TestEveryNodeKindAnswersAVisibilityPredicate: a viewer read no record call of graphReads names
// (Closure, whose one record call names its read at run time, itself reported) is reported, and
// so are a read taking no acting person that readsWithoutAViewer does not name (the plant
// PlantedRead, and one through a batch), and an entry of the census that names a viewer read, one
// that names a read that is gone, and one an init of a test file adds that names a read that is
// gone; viewer reads the census records (through a model.Actor, a *model.Actor and a batch), reads
// the census names (a function, a method by its receiver's type, a pointer receiver without its
// star, one an init adds), an unexported read, a function that reads nothing and a test file's
// read are not.
func TestAReadNeitherCensusHoldsIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, analysistest.TestData())
}

// A package whose source holds no read for a viewer is reported at its package clause.
func TestAPackageWithNoViewerReadIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, filepath.Join(analysistest.TestData(), "noviewer"))
}
