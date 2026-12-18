package paralleltests_test

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/paralleltests"
)

// module is the import path of this module, packages/envoy.
const module = report.ModulePath

// In each package of paralleltests.Packages, over a census package's internal and external test
// files: a test that neither calls t.Parallel() first nor gives a reason is reported (one that
// calls it after another statement, on another test's *testing.T, in a defer or in a subtest
// alone, one whose marker gives no reason, one whose reason is on the marker's next line, follows
// an empty // line, follows a statement or another comment, or stands above the test, one with an
// unnamed parameter, an empty one, one under another import name of testing or a dot import, one
// of the external test package), and so are a test that says it is not parallel and calls
// t.Parallel() first, after another statement, behind an if, through a method value or in a
// closure over its t, and a test whose reason names a line (logtest.go:36, logtest.go#L36, a bare
// :85 after a space or in parentheses, line 85, line and 85 split by a tab, lines 85-90 across a
// line break, a citation on the comment's second line). t.Parallel() first, in parentheses or on a
// parenthesized t, a reason that names a call, an address with its host and a time of day, a
// subtest's own t.Parallel() under a serial test, a parameter under another import name or a dot
// import, a function go test does not run, a non-test file's function and every test of a package
// outside the census are not reported.
func TestEachTestThatBreaksTheRuleIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), paralleltests.Analyzer,
		module+"/internal/bus",
		module+"/internal/other")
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
	if got, _ := linttest.Diagnostics(t, analysistest.TestData(), paralleltests.Analyzer, plain); !slices.Equal(got, want) {
		t.Errorf("the diagnostics are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// In cmd/dispatch, which paralleltests.Tagged names with the tag memory, the rule judges the tests
// of each test file whose constraint is `//go:build memory` alone, of the command's package and of
// its external test package, whatever the file's name and a comment above its constraint. It
// reports a test file whose constraint names the tag in a disjunction or a negation at that
// constraint, and none of that file's tests. It judges no test of a file with no constraint, of
// another tag or of a longer tag that holds the tag's name, and no function or constraint of a
// non-test file. The first run has no tag, so the build leaves the files of the tag out and the
// command's own passes read them; the second has the tag, as each linux tag set of CI does, so
// the build compiles them. A file that one run leaves out and the other compiles is reported in
// both, with the same message.
func TestATaggedPackageIsJudgedOnTheTestsOfItsTagAlone(t *testing.T) {
	// Not parallel: its second run sets GOFLAGS for the whole process (t.Setenv), which the go command of analysistest's loader reads.
	const (
		plain    = module + "/cmd/dispatch"
		variant  = plain + " [" + plain + ".test]"
		external = plain + "_test [" + plain + ".test]"
		dir      = "cmd/dispatch/"
		serial   = " neither calls t.Parallel() as its first statement nor gives a reason in a `// Not parallel:` comment on its first line; " +
			"call t.Parallel() first, or write on the test's first line `// Not parallel:` and the call or bound that keeps it from running beside the others, never a line (docs/testing.md)"
		shaped = ": paralleltests: the constraint names the tag memory in a shape other than `//go:build memory` alone, so the rule reads none of this file's tests; " +
			"the tagged-tests wrapper's tag filter (TaggedFilter in tools/bazelci/cmd/tagged-tests) refuses such a file, which fails the tag's Bazel target before any of its tests runs: put the tag's tests in a file constrained by `//go:build memory` alone"
	)
	ofTheTag := func(id string) []string {
		return []string{
			id + " " + dir + "memory_test.go:8: paralleltests: TestBreaksOfTheTag" + serial,
			id + " " + dir + "rows_test.go:9: paralleltests: TestBreaksInAFileOfTheTagNamedOtherwise" + serial,
		}
	}
	outside := func(id string) string {
		return id + " " + dir + "memory_external_test.go:8: paralleltests: TestBreaksOutsideOfTheTag" + serial
	}
	for _, run := range []struct {
		tags string
		want []string
	}{
		{want: slices.Concat(ofTheTag(plain), ofTheTag(variant), []string{
			outside(plain), outside(variant),
			plain + " " + dir + "shaped_test.go:1" + shaped, variant + " " + dir + "shaped_test.go:1" + shaped,
			variant + " " + dir + "negated_test.go:1" + shaped,
		})},
		{tags: "memory", want: slices.Concat(ofTheTag(variant), []string{
			outside(external),
			variant + " " + dir + "shaped_test.go:1" + shaped,
			plain + " " + dir + "negated_test.go:1" + shaped, variant + " " + dir + "negated_test.go:1" + shaped,
		})},
	} {
		if run.tags != "" {
			t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -tags="+run.tags))
		}
		slices.Sort(run.want)
		if got, _ := linttest.Diagnostics(t, analysistest.TestData(), paralleltests.Analyzer, plain); !slices.Equal(got, run.want) {
			t.Errorf("with tags %q the diagnostics are\n%s\nwant\n%s", run.tags, strings.Join(got, "\n"), strings.Join(run.want, "\n"))
		}
	}
}

// A test file the build leaves out that does not parse is reported at the package clause of the
// package's first file: a rule that cannot read a file passes nothing in it.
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
	got, _ := linttest.Diagnostics(t, dir, paralleltests.Analyzer, module+"/cmd/listener")
	if len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Errorf("the diagnostics are\n%s\nwant one that starts\n%s", strings.Join(got, "\n"), want)
	}
}

// Each path of paralleltests.Packages and of paralleltests.Tagged names a directory of the module
// that holds a _test.go file, so an entry whose package was moved, deleted or left with no test
// fails here: a rule that judges a package with no test file passes nothing. It reads the names in
// each directory, not the files. No path is in both, since a package is judged whole or on one
// tag's tests, not both.
func TestEveryCensusPackageHasATest(t *testing.T) {
	t.Parallel()
	moduleDir := filepath.Join("..", "..", "..")
	type entry struct{ census, path string }
	var entries []entry
	for _, path := range paralleltests.Packages {
		entries = append(entries, entry{"paralleltests.Packages", path})
	}
	for _, path := range slices.Sorted(maps.Keys(paralleltests.Tagged)) {
		entries = append(entries, entry{"paralleltests.Tagged", path})
		if slices.Contains(paralleltests.Packages, path) {
			t.Errorf("paralleltests.Packages and paralleltests.Tagged both name %s", path)
		}
	}
	for _, census := range entries {
		relative, ok := strings.CutPrefix(census.path, module+"/")
		if !ok {
			t.Errorf("%s names %s, which is no package path of module %s", census.census, census.path, module)
			continue
		}
		files, err := os.ReadDir(filepath.Join(moduleDir, filepath.FromSlash(relative)))
		if err != nil {
			t.Errorf("%s names %s, whose directory the test cannot read: %v", census.census, census.path, err)
			continue
		}
		if !slices.ContainsFunc(files, func(file fs.DirEntry) bool {
			return file.Type().IsRegular() && strings.HasSuffix(file.Name(), "_test.go")
		}) {
			t.Errorf("%s names %s, whose directory holds no _test.go file", census.census, census.path)
		}
	}
}
