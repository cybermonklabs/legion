package fixtureimports

import (
	"go/token"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/fixtureimports/fixtures"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

var Analyzer = newAnalyzer(issuecolumns.Writers)

const serverPackage = report.ModulePath + "/cmd/dispatch"

// Fixtures is how many writers of issuecolumns.Writers the rule holds to the exemption: the
// delivery history fixture, the command bar evaluation seed, the two corpus fixtures and the rows
// of the owner function proofs.
const Fixtures = 5

func newAnalyzer(writers []issuecolumns.Writer) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "fixtureimports",
		Doc:      "reports ordinary-source imports of registered shared test fixtures, and, in the pass of cmd/dispatch, imports of writers that issuecolumns.Writers exempts as imported by no package of the server",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

func run(pass *analysis.Pass, writers []issuecolumns.Writer) error {
	judgeSharedImports(pass)
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || pass.Pkg.Path() != serverPackage {
		return nil
	}
	type exempt struct{ writer, pkg string }
	var fixtures []exempt
	for _, writer := range writers {
		if writer.ServerImportsNone {
			fixtures = append(fixtures, exempt{writer: writer.Path, pkg: program.PackageOf(writer.Path)})
		}
	}
	if len(fixtures) != Fixtures {
		report.Absence(pass, token.NoPos, "issuecolumns.Writers names %d writers as imported by no package of the server, want the %d fixtures the rule holds to that exemption",
			len(fixtures), Fixtures)
	}
	p := result.Program()
	server := p.Package(serverPackage)
	if server == nil {
		return nil
	}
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
				if target.Path == fixture.pkg || strings.HasPrefix(target.Path, fixture.pkg+"/") {
					program.Report(pass, pkg.Site(imported.At), "the server program imports %s, which declares functions in the directory of %s, a writer issuecolumns.Writers exempts as imported by no package of the server: a request would reach writes R26 never judges",
						strings.TrimPrefix(target.Path, report.ModulePath+"/"), fixture.writer)
				}
			}
		}
	}
	return nil
}

func judgeSharedImports(pass *analysis.Pass) {
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); !ok {
			continue
		}
		for _, imported := range file.Imports {
			path, err := strconv.Unquote(imported.Path.Value)
			if err == nil && fixtures.TestOnly(path) {
				report.Reportf(pass, imported.Pos(), "a non-test file imports the shared test fixture %s: only _test.go files may import a package exempt from production writer rules", path)
			}
		}
	}
}
