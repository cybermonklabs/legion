package searchcallers_test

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

	"github.com/sjawhar/envoy/internal/lint/searchcallers"
)

// apiPackage is the package the rule reads.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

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

// runTestPass runs the analyzer over package api of the tree at dir, and holds that the rule is
// judged in the package's test pass alone. analysistest checks each pass against the // want rows
// of its own files, so the test pass, whose files are the package's and its test files, matches
// every row, and the plain pass, which reports nothing, leaves each row of a non-test file
// unmatched once: exactly those complaints, and no other, are what a right answer gives.
func runTestPass(t *testing.T, dir string) {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, searchcallers.Analyzer, apiPackage)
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
	source := filepath.Join(dir, "src", filepath.FromSlash(apiPackage))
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
				want = append(want, apiPackage+"/"+entry.Name()+":"+strconv.Itoa(index+1))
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

// The rule of the deleted TestEveryCallerOfRunSearchIsAnEntryPointTheRecordTestDrives: a
// declaration that names runSearch and that searchEntryPoints does not name is reported at its
// first such selector (the deleted test's planted method plantedSearch, a plain function calling
// it twice, a method expression outside every function), and so are a name of the census that
// calls runSearch nowhere (one whose declaration is gone, one whose declaration names runSearch
// only in a comment) and a key the rule cannot read; entry points the census names, calling
// runSearch, calling it in a function literal or taking it as a method value, an identifier
// runSearch outside a selector and a test file's call are not.
func TestACallerTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, analysistest.TestData())
}

// A test pass with no census is reported at the package clause of api's first file, a package
// whose source names runSearch nowhere at runSearch's declaration (its census's names each stale),
// and a census that is no composite literal at its value.
func TestAGoneCensusOrCallerIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "nocaller", "notliteral"} {
		runTestPass(t, filepath.Join(analysistest.TestData(), tree))
	}
}
