package fixtureimports

import (
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = newAnalyzer(Writers)

const serverPackage = report.ModulePath + "/cmd/dispatch"

// Writers are the files that write an issue's status, labels or parent into a database no server
// reads yet, each in a package that no package of the server imports.
var Writers = []string{
	"going/eval/write.go",
	"internal/dispatch/delivery/deliveryseed/deliveryseed.go",
	"internal/dispatch/store/storetest/listseed/listseed.go",
	"internal/dispatch/store/storetest/issuelistseed/issuelistseed.go",
}

// Fixtures is how many writers Writers names: the delivery history fixture, the command bar
// evaluation seed and the two corpus fixtures.
const Fixtures = 4

func newAnalyzer(writers []string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "fixtureimports",
		Doc:      "reports, in the pass of cmd/dispatch, each import by a non-test file of the server program of the package of a writer that fixtureimports.Writers exempts as imported by no package of the server",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

func run(pass *analysis.Pass, writers []string) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || pass.Pkg.Path() != serverPackage {
		return nil
	}
	type exempt struct{ writer, pkg string }
	var fixtures []exempt
	for _, writer := range writers {
		fixtures = append(fixtures, exempt{writer: writer, pkg: program.PackageOf(writer)})
	}
	if len(fixtures) != Fixtures {
		report.Absence(pass, token.NoPos, "fixtureimports.Writers names %d writers as imported by no package of the server, want the %d fixtures the rule holds to that exemption",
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
					program.Report(pass, pkg.Site(imported.At), "the server program imports %s, which declares functions in the directory of %s, a writer fixtureimports.Writers exempts as imported by no package of the server: a request would reach writes R26 never judges",
						strings.TrimPrefix(target.Path, report.ModulePath+"/"), fixture.writer)
				}
			}
		}
	}
	return nil
}
