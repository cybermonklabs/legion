// Package paralleltests holds the rule of a package whose tests run beside each other
// (docs/testing.md, "A test in a package whose tests run beside each other") for each package of
// this module that Packages names: each top-level test of the package calls t.Parallel() as its
// first statement, or gives the reason it cannot in a `// Not parallel:` comment on its first line,
// a reason that names the call or the bound that makes the test serial, never a line of a file,
// which the next edit above that line makes false; and a test that says it is not parallel calls
// t.Parallel() nowhere in its own code. go test starts no parallel test until every serial one has
// run, so a test that does neither runs alone, for a reason nobody wrote down. The check of a test
// file is package testparallel's (testparallel.Breaks), which the daemon module's packages run from
// a test of their own (testparallel.Require); this analyzer runs it in CI's vet step.
//
// The rule reads each _test.go file of a package Packages names, by the package's import path less
// a trailing _test, so an external test package is judged with its package, as Require reads
// every test file of the directory. go vet builds no file its build constraints leave out, and such
// a file still runs in some lane (cmd/listener's //go:build odatrace test, which no linux tag set
// of CI selects), so the rule also parses each _test.go file of pass.IgnoredFiles whose package
// clause names the package or its external test package, with its comments, and judges it the
// same way. go vet gives the files the build leaves out to the pass of a directory's own package
// (its test variant, where it has internal test files) and none to the pass of its external test
// package, so that pass reads each of them. A file that one tag set leaves out and another builds
// is judged in both runs, with the same message.
//
// A vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to a file the build leaves out: go vet reuses the package's result, and the rule does not
// read the changed file. A local run therefore uses an empty GOCACHE, as CI's code-rules step does:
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

// Analyzer reports each top-level test of a package Packages names that breaks the rule of a
// package whose tests run beside each other.
var Analyzer = &analysis.Analyzer{
	Name: "paralleltests",
	Doc:  "reports a top-level test of a package paralleltests.Packages names that neither calls t.Parallel() as its first statement nor gives a reason in a `// Not parallel:` comment on its first line, that calls t.Parallel() under such a comment, or whose reason names a line of a file",
	Run:  run,
}

// Packages is every package of this module whose tests run beside each other, by import path, and
// the rule judges these alone. A package that comes to run its tests beside each other adds its
// path here in the change that makes it so (docs/testing.md). TestEveryCensusPackageHasATest
// holds that each names a directory of the module that holds a test file.
var Packages = []string{
	"github.com/sjawhar/envoy/cmd/cipherd",
	"github.com/sjawhar/envoy/cmd/listener",
	"github.com/sjawhar/envoy/internal/bus",
	"github.com/sjawhar/envoy/internal/cipher/api",
	"github.com/sjawhar/envoy/internal/cipher/helper",
	"github.com/sjawhar/envoy/internal/cipher/natscallout",
	"github.com/sjawhar/envoy/internal/cipher/requests",
	"github.com/sjawhar/envoy/internal/cipherclient",
	"github.com/sjawhar/envoy/internal/cmdtest",
	"github.com/sjawhar/envoy/internal/contracts",
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/architecture",
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes",
	"github.com/sjawhar/envoy/internal/dispatch/docs",
	"github.com/sjawhar/envoy/internal/dispatch/duty",
	"github.com/sjawhar/envoy/internal/dispatch/events",
	"github.com/sjawhar/envoy/internal/dispatch/files",
	"github.com/sjawhar/envoy/internal/dispatch/horizontest",
	"github.com/sjawhar/envoy/internal/dispatch/processes",
	"github.com/sjawhar/envoy/internal/dispatch/redeliver",
	"github.com/sjawhar/envoy/internal/dispatch/refs",
	"github.com/sjawhar/envoy/internal/dispatch/routes",
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers",
	"github.com/sjawhar/envoy/internal/dispatch/startup",
	"github.com/sjawhar/envoy/internal/dispatch/textversions",
	"github.com/sjawhar/envoy/internal/integration",
	"github.com/sjawhar/envoy/internal/pglisten",
	"github.com/sjawhar/envoy/internal/testport",
	"github.com/sjawhar/envoy/internal/textcheck",
	"github.com/sjawhar/envoy/natsversion",
	"github.com/sjawhar/envoy/natsversion/cmd/natsfloor",
}

func run(pass *analysis.Pass) (any, error) {
	if !slices.Contains(Packages, strings.TrimSuffix(pass.Pkg.Path(), "_test")) {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			judge(pass, file)
		}
	}
	if strings.HasSuffix(pass.Pkg.Path(), "_test") {
		return nil, nil
	}
	isTest := func(name string) bool { return strings.HasSuffix(name, "_test.go") }
	for file := range astread.IgnoredFiles(pass, parser.ParseComments|parser.SkipObjectResolution, "a test file", isTest) {
		if file.Name.Name == pass.Pkg.Name() || file.Name.Name == pass.Pkg.Name()+"_test" {
			judge(pass, file)
		}
	}
	return nil, nil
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
