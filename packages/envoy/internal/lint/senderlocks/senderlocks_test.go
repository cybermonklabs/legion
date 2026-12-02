package senderlocks_test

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

	"github.com/sjawhar/envoy/internal/lint/senderlocks"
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
	results := analysistest.Run(&complaints, dir, senderlocks.Analyzer, apiPackage)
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

// The rule of the deleted TestTheLockSiteListNamesTheSendersLocks, with each fault its controls
// planted: a census name no function takes the lock under (claimKnown, renamed
// claimKnownRenamed), a function taking the lock that the census does not name (the renamed one,
// through a local alias, a plain function, and the plant lockedCount), a lock in a function
// literal and in one inside another, the mutex handed to a helper and its Lock taken as a value,
// a lock in a range over a function (and over slices.Values, the control of a value whose type
// rested on an import, which the rule now reads), a deferred lock, one started on a goroutine,
// one in a generic function, a park that is not a lane's, and an entry whose key the rule cannot
// read, are reported; listed methods and functions locking directly, through an alias and a copy
// of it, in parentheses and in a range over a map, an Unlock, a blank assignment, a write of the
// field, another type's mu, and a test file's locks are not.
func TestALockSiteTheCensusDoesNotNameIsReported(t *testing.T) {
	t.Parallel()
	runTestPass(t, analysistest.TestData())
}

// A test pass of package api with no census, one with no mentionSender holding mu, and one in
// which no Lock of the mutex is left (each entry stale, park unnamed) are each reported.
func TestAGoneCensusSenderOrLockIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nocensus", "nosender", "nolock"} {
		runTestPass(t, filepath.Join(analysistest.TestData(), tree))
	}
}
