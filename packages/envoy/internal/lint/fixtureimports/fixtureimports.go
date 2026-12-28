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

// Writers are the files that seed issue rows, with their status, labels or parent, into a database
// that no server reads yet. The server must not import their packages, or a request could reach
// such a write.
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
		Doc:      "reports, in the pass of cmd/dispatch, each import by a non-test file of the server program of a package that seeds issue rows (fixtureimports.Writers)",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

func run(pass *analysis.Pass, writers []string) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || pass.Pkg.Path() != serverPackage {
		return nil
	}
	type seed struct{ writer, pkg string }
	var fixtures []seed
	for _, writer := range writers {
		fixtures = append(fixtures, seed{writer: writer, pkg: program.PackageOf(writer)})
	}
	if len(fixtures) != Fixtures {
		report.Absence(pass, token.NoPos, "fixtureimports.Writers names %d files that seed issue rows, want %d",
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
					program.Report(pass, pkg.Site(imported.At), "the server program imports %s, which declares functions in the directory of %s: the server must not import a package that seeds issue rows (fixtureimports.Writers), or a request could reach its writes",
						strings.TrimPrefix(target.Path, report.ModulePath+"/"), fixture.writer)
				}
			}
		}
	}
	return nil
}
