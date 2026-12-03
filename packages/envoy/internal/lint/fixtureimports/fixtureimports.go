// Package fixtureimports holds the exemption of issuecolumns.Writers that rests on what the
// server imports: a writer whose reason ends issuecolumns.ServerImportsNone may write an issue's
// status, labels or parent past R26's guard only because no request reaches it, since no package
// of the server imports its package (today the delivery history fixture,
// internal/dispatch/delivery/deliveryseed). A server package that imported it would let a request
// reach writes R26 never judges.
//
// The rule is judged in the pass of the server, cmd/dispatch, alone: the server program is every
// package of the module its non-test files import, directly or through another (package
// program's summary of each package's own imports), and the tests import the fixtures by design.
// Each import, by a package of that program, of a package in the directory of such a writer's
// file or below it that declares a function is reported at the import. The exemption is held to
// the one fixture it names, so a rule that judged no writer cannot pass unseen.
package fixtureimports

import (
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

// Analyzer reports, in the pass of cmd/dispatch, each import of the package of a writer
// issuecolumns.Writers exempts as imported by no server package.
var Analyzer = newAnalyzer(issuecolumns.Writers)

// serverPackage is the server's main package, whose pass judges the rule.
const serverPackage = modulePath + "/cmd/dispatch"

// modulePath is the module's import path, which a message leaves out of a package's.
const modulePath = "github.com/sjawhar/envoy"

// newAnalyzer is the rule over writers, the census whose exemptions it holds.
func newAnalyzer(writers []issuecolumns.Writer) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "fixtureimports",
		Doc:      "reports, in the pass of cmd/dispatch, each import by the server program of the package of a writer that issuecolumns.Writers exempts as imported by no package of the server",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

func run(pass *analysis.Pass, writers []issuecolumns.Writer) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || pass.Pkg.Path() != serverPackage {
		return nil
	}
	var fixtures []string
	for _, writer := range writers {
		if strings.HasSuffix(writer.Reason, issuecolumns.ServerImportsNone) {
			fixtures = append(fixtures, program.PackageOf(writer.Path))
		}
	}
	if len(fixtures) != 1 {
		report.Absence(pass, token.NoPos, "issuecolumns.Writers names %d writers as imported by no package of the server, want the one fixture, so the rule holds no exemption it was written for",
			len(fixtures))
	}
	p := result.Program()
	server := p.Package(serverPackage)
	if server == nil {
		return nil
	}
	// The server program is what the non-test files of cmd/dispatch import, directly or through
	// another package; a test variant's pass holds its test files' imports besides.
	held := map[string]bool{server.Path: true}
	for queue := []*program.Package{server}; len(queue) > 0; queue = queue[1:] {
		for _, imported := range queue[0].Imports {
			if pkg := p.Package(imported.Path); pkg != nil && !held[pkg.Path] {
				held[pkg.Path] = true
				queue = append(queue, pkg)
			}
		}
	}
	for _, pkg := range p.Packages {
		if !held[pkg.Path] {
			continue
		}
		for _, imported := range pkg.Imports {
			target := p.Package(imported.Path)
			if target == nil || target.Declared == 0 {
				continue
			}
			for _, fixture := range fixtures {
				if target.Path == fixture || strings.HasPrefix(target.Path, fixture+"/") {
					program.Report(pass, pkg.Site(imported.At), "the server program imports %s, which declares functions in the directory of %s, a writer issuecolumns.Writers exempts as imported by no package of the server: a request would reach writes R26 never judges",
						strings.TrimPrefix(target.Path, modulePath+"/"), writerOf(writers, fixture))
				}
			}
		}
	}
	return nil
}

// writerOf is the file of the exempt writer whose package is fixture.
func writerOf(writers []issuecolumns.Writer, fixture string) string {
	for _, writer := range writers {
		if program.PackageOf(writer.Path) == fixture {
			return writer.Path
		}
	}
	return fixture
}
