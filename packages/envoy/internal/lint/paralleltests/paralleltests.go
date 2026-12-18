// Package paralleltests holds the rule of a package whose tests run beside each other
// (docs/testing.md, "A test in a package whose tests run beside each other") for each package of
// this module that Packages names, and for the tests of one build tag of each package that Tagged
// names: each top-level test calls t.Parallel() as its first statement, or gives the reason it
// cannot in a `// Not parallel:` comment on its first line, and a test that says it is not
// parallel calls t.Parallel() nowhere in its own code. docs/testing.md asks that the reason name
// the call or the bound that makes the test serial; the rule refuses a comment that gives no
// reason on that line, and a reason that names a line of a file, which the next edit above that
// line makes false. go test starts no parallel test until every serial one has run, so a test that
// does neither runs alone, for a reason nobody wrote down. The check of a test file is package
// testparallel's (testparallel.Breaks, with testparallel.TagOf for a file's build tag), which the
// daemon module's packages run from a test of their own (testparallel.Require); this analyzer
// runs it in the code-rule vets (//packages/envoy:code_rules_vet_<n>).
//
// The rule reads each _test.go file of a package Packages names, by the package's import path less
// a trailing _test, so an external test package is judged with its package, as Require reads
// every test file of the directory. Of a package Tagged names it reads only the test files whose
// constraint is `//go:build <tag>` alone, whatever their names, and it reports a test file whose
// constraint names the tag in another shape (a disjunction, a negation) at that constraint, and
// none of that file's tests. go vet builds no file its build constraints leave out, and such a
// file still runs in some lane (cmd/listener's //go:build odatrace test, which no linux tag set of
// CI selects), so the rule also parses each _test.go file of pass.IgnoredFiles whose package
// clause names the package or its external test package, with its comments, and judges it the
// same way. The files the build leaves out reach the passes of a directory's own package, and none
// reaches the pass of its external test package, so those passes read each of them. A file that
// one tag set leaves out and another builds is judged in both runs, with the same message.
//
// A vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to a file the build leaves out: go vet reuses the package's result, and the rule does not
// read the changed file. A local run therefore uses an empty GOCACHE, as the Bazel tests
// //packages/envoy:code_rules_vet_<n> do, each with a GOCACHE of its own under its TEST_TMPDIR:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; status=$?; rm -rf -- "$dir"; [ "$status" -eq 0 ]
package paralleltests

import (
	"go/ast"
	"go/parser"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/testparallel"
)

// Analyzer reports each top-level test of a package Packages names, or of a test file of the tag
// Tagged gives its package, that breaks the rule of a package whose tests run beside each other,
// and each test file of such a package whose constraint names that tag in another shape.
var Analyzer = &analysis.Analyzer{
	Name: "paralleltests",
	Doc:  "reports a top-level test of a package paralleltests.Packages names, or of a test file of the build tag paralleltests.Tagged gives its package, that neither calls t.Parallel() as its first statement nor gives a reason in a `// Not parallel:` comment on its first line, that calls t.Parallel() under such a comment, or whose reason names a line of a file, and a test file of a package paralleltests.Tagged names whose constraint names its tag in a shape other than the tag alone",
	Run:  run,
}

// Packages is every package of this module whose tests run beside each other, by import path: the
// rule judges every test of these. A package that comes to run its tests beside each other adds
// its path here in the change that makes it so (docs/testing.md). TestEveryCensusPackageHasATest
// holds that each names a directory of the module that holds a test file.
var Packages = []string{
	"github.com/sjawhar/envoy/cmd/cipherd",
	"github.com/sjawhar/envoy/cmd/listener",
	"github.com/sjawhar/envoy/internal/bus",
	"github.com/sjawhar/envoy/internal/cipher/api",
	"github.com/sjawhar/envoy/internal/cipher/helper",
	"github.com/sjawhar/envoy/internal/cipher/natscallout",
	"github.com/sjawhar/envoy/internal/cipher/oauth",
	"github.com/sjawhar/envoy/internal/cipher/requests",
	"github.com/sjawhar/envoy/internal/cipherclient",
	"github.com/sjawhar/envoy/internal/cmdtest",
	"github.com/sjawhar/envoy/internal/contracts",
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/architecture",
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes",
	"github.com/sjawhar/envoy/internal/dispatch/delivery",
	"github.com/sjawhar/envoy/internal/dispatch/docs",
	"github.com/sjawhar/envoy/internal/dispatch/duty",
	"github.com/sjawhar/envoy/internal/dispatch/events",
	"github.com/sjawhar/envoy/internal/dispatch/files",
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore",
	"github.com/sjawhar/envoy/internal/dispatch/processes",
	"github.com/sjawhar/envoy/internal/dispatch/redeliver",
	"github.com/sjawhar/envoy/internal/dispatch/refs",
	"github.com/sjawhar/envoy/internal/dispatch/routes",
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers",
	"github.com/sjawhar/envoy/internal/dispatch/startup",
	"github.com/sjawhar/envoy/internal/dispatch/store",
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay",
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore",
	"github.com/sjawhar/envoy/internal/dispatch/store/projectowners",
	"github.com/sjawhar/envoy/internal/dispatch/textversions",
	"github.com/sjawhar/envoy/internal/integration",
	"github.com/sjawhar/envoy/internal/pglisten",
	"github.com/sjawhar/envoy/internal/session",
	"github.com/sjawhar/envoy/internal/textcheck",
	"github.com/sjawhar/envoy/natsversion",
	"github.com/sjawhar/envoy/natsversion/cmd/natsfloor",
}

// Tagged is every package of this module whose tests of one build tag alone run beside each other,
// by import path, with that tag: the rule judges the tests of each test file of these whose
// constraint is `//go:build <tag>` alone, and no other test (testparallel.TagOf). It holds a
// package whose test files of other builds do not keep the rule, as cmd/dispatch's do not.
var Tagged = map[string]string{
	"github.com/sjawhar/envoy/cmd/dispatch": "memory",
}

func run(pass *analysis.Pass) (any, error) {
	path := strings.TrimSuffix(pass.Pkg.Path(), "_test")
	tag, tagged := Tagged[path]
	if !tagged && !slices.Contains(Packages, path) {
		return nil, nil
	}
	read := func(file *ast.File) {
		if !tagged || ofTag(pass, file, tag) {
			judge(pass, file)
		}
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			read(file)
		}
	}
	if strings.HasSuffix(pass.Pkg.Path(), "_test") {
		return nil, nil
	}
	isTest := func(name string) bool { return strings.HasSuffix(name, "_test.go") }
	for file := range astread.IgnoredFiles(pass, parser.ParseComments|parser.SkipObjectResolution, "a test file", isTest) {
		if file.Name.Name == pass.Pkg.Name() || file.Name.Name == pass.Pkg.Name()+"_test" {
			read(file)
		}
	}
	return nil, nil
}

// ofTag is whether test file is one of tag's by testparallel.TagOf, whose tests the rule judges in
// a package Tagged names. A file whose constraint names the tag in another shape is reported at
// that constraint, with testparallel.TagRemedy.
func ofTag(pass *analysis.Pass, file *ast.File, tag string) bool {
	tagging, line, err := testparallel.TagOf(file, tag)
	switch {
	case err != nil:
		report.Reportf(pass, line.Pos(), "the rule cannot parse this test file's constraint: %v", err)
	case tagging == testparallel.Misshapen:
		report.Reportf(pass, line.Pos(), "the constraint names the tag %s in a shape other than `//go:build %s` alone, so the rule reads none of this file's tests; %s",
			tag, tag, testparallel.TagRemedy(tag))
	}
	return tagging == testparallel.OfTag
}

// judge reports each test of file that breaks the rule at its declaration, with the words
// testparallel.Require fails with. Breaks names the declaration by its token.Position, whose
// offset places it in file's token.File.
func judge(pass *analysis.Pass, file *ast.File) {
	tokenFile := pass.Fset.File(file.Pos())
	for _, found := range testparallel.Breaks(pass.Fset, file) {
		if !found.Alone {
			report.Reportf(pass, tokenFile.Pos(found.Position.Offset), "%s %s; %s", found.Name, found.Note, testparallel.Remedy)
		}
	}
}
