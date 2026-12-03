package paralleltests_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/paralleltests"
)

// module is the import path of this module, packages/envoy.
const module = "github.com/sjawhar/envoy"

// The rule of the deleted TestEveryTestCallsParallelOrSaysWhyNot, one in each package of
// paralleltests.Packages, over a census package's internal and external test files: a test that
// neither calls t.Parallel() first nor gives a reason is reported (one that calls it after another
// statement, on another test's *testing.T, in a defer or in a subtest alone, one whose marker gives
// no reason, one whose reason is on the marker's next line, follows an empty // line, follows a
// statement or another comment, or stands above the test, one with an unnamed parameter, an empty
// one, one under another import name of testing or a dot import, one of the external test
// package), and so are a test that says it is not parallel and calls t.Parallel() first, after
// another statement, behind an if, through a method value or in a closure over its t, and a test
// whose reason names a line (logtest.go:36, logtest.go#L36, a bare :85 after a space or in
// parentheses, line 85, line and 85 split by a tab, lines 85-90 across a line break, a citation on
// the comment's second line). t.Parallel() first, in parentheses or on a parenthesized t, a reason
// that names a call, an address with its host and a time of day, a subtest's own t.Parallel()
// under a serial test, a parameter under another import name or a dot import, a function go test
// does not run, a non-test file's function and every test of a package outside the census are not
// reported.
func TestEachTestThatBreaksTheRuleIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), paralleltests.Analyzer,
		module+"/internal/bus",
		module+"/internal/other")
}

// recorder takes analysistest's complaints in place of a *testing.T.
type recorder struct {
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// unexpected is analysistest's complaint for a diagnostic no // want row matched. A diagnostic in
// a file the build leaves out is one, since analysistest reads no // want row of such a file.
var unexpected = regexp.MustCompile(`^(\S+):\d+:\d+: unexpected diagnostic: paralleltests: `)

// diagnostics runs the analyzer under a recorder over the package of the tree at dir that pattern
// names, and answers each diagnostic of each pass as "<package id> <file relative to the module
// directory>:<line>: <message>", sorted. It fails the test on any complaint of analysistest but an
// unexpected diagnostic: the tree holds no // want row.
func diagnostics(t *testing.T, dir, pattern string) []string {
	t.Helper()
	moduleDir := filepath.Join(dir, "src", filepath.FromSlash(module))
	var complaints recorder
	results := analysistest.Run(&complaints, dir, paralleltests.Analyzer, pattern)
	for _, complaint := range complaints.errors {
		if !unexpected.MatchString(complaint) {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	var found []string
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
			found = append(found, fmt.Sprintf("%s %s:%d: %s", result.Action.Package.ID, filepath.ToSlash(file), position.Line, diagnostic.Message))
		}
	}
	slices.Sort(found)
	return found
}

// A test in a file the build leaves out (//go:build odatrace, which no linux tag set of CI selects)
// that breaks the rule is reported from the file's syntax, one of the command's own package and one
// of its external test package, each in the passes of the command's own package (go vet runs one
// of them, the test variant, and gives the external test package's pass no file the build leaves
// out), and none in the external test package's pass. A test there that runs alone for its reason
// is not reported, nor is a test file the build leaves out whose package clause names another
// package, nor a function of a non-test file the build leaves out.
func TestATestInAFileTheBuildLeavesOutIsReported(t *testing.T) {
	t.Parallel()
	const (
		plain   = module + "/cmd/listener"
		variant = plain + " [" + plain + ".test]"
		dir     = "cmd/listener/"
		message = " neither calls t.Parallel() as its first statement nor gives a reason in a `// Not parallel:` comment on its first line; " +
			"call t.Parallel() first, or write on the test's first line `// Not parallel:` and the call or bound that keeps it from running beside the others, never a line (docs/testing.md)"
	)
	var want []string
	for _, id := range []string{plain, variant} {
		want = append(want,
			id+" "+dir+"odatrace_test.go:8: paralleltests: TestBreaksBehindATag"+message,
			id+" "+dir+"odatrace_external_test.go:9: paralleltests: TestBreaksOutsideBehindATag"+message)
	}
	slices.Sort(want)
	if got := diagnostics(t, analysistest.TestData(), plain); !slices.Equal(got, want) {
		t.Errorf("the diagnostics are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A test file the build leaves out that does not parse is reported at the package clause of the
// package's first file, as the deleted test failed on a test file it could not parse: a rule that
// cannot read a file passes nothing in it.
func TestATestFileTheRuleCannotParseIsReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	listener := filepath.Join(dir, "src", filepath.FromSlash(module), "cmd", "listener")
	if err := os.MkdirAll(listener, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"main.go":         "package main\n\nfunc main() {}\n",
		"garbled_test.go": "//go:build odatrace\n\npackage main\n\nimport \"testing\"\n\nfunc TestGarbled(t *testing.T) {\n",
	} {
		if err := os.WriteFile(filepath.Join(listener, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const want = module + "/cmd/listener cmd/listener/main.go:1: paralleltests: the rule cannot parse garbled_test.go, a test file the build leaves out: "
	got := diagnostics(t, dir, module+"/cmd/listener")
	if len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Errorf("the diagnostics are\n%s\nwant one that starts\n%s", strings.Join(got, "\n"), want)
	}
}

// Each path of paralleltests.Packages names a directory of the module that holds a _test.go file,
// so an entry whose package was moved, deleted or left with no test fails here, as the deleted
// test failed a directory where it read no test: a rule that judges a package with no test file
// passes nothing. It reads the names in each directory, not the files.
func TestEveryCensusPackageHasATest(t *testing.T) {
	t.Parallel()
	moduleDir := filepath.Join("..", "..", "..")
	for _, path := range paralleltests.Packages {
		relative, ok := strings.CutPrefix(path, module+"/")
		if !ok {
			t.Errorf("paralleltests.Packages names %s, which is no package path of module %s", path, module)
			continue
		}
		entries, err := os.ReadDir(filepath.Join(moduleDir, filepath.FromSlash(relative)))
		if err != nil {
			t.Errorf("paralleltests.Packages names %s, whose directory the test cannot read: %v", path, err)
			continue
		}
		if !slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
			return entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), "_test.go")
		}) {
			t.Errorf("paralleltests.Packages names %s, whose directory holds no _test.go file", path)
		}
	}
}
