package pgmigrateimports

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:      "pgmigrateimports",
	Doc:       "reports an import of a non-test file of internal/pgmigrate that reaches a package of github.com/pganalyze/pg_query_go or the root package of github.com/wasilibs/go-pgquery, either of which links libpg_query's C parser in a cgo build",
	Run:       run,
	FactTypes: []analysis.Fact{new(Reach)},
}

const (
	pgmigratePackage = report.ModulePath + "/internal/pgmigrate"
	pgQuery          = "github.com/pganalyze/pg_query_go"
	goPgQuery        = "github.com/wasilibs/go-pgquery"
)

type Reach struct {
	Packages []string
}

func (*Reach) AFact() {}

func (r *Reach) String() string { return "reaches " + strings.Join(r.Packages, " ") }

func refused(path string) bool {
	return path == goPgQuery || path == pgQuery || strings.HasPrefix(path, pgQuery+"/")
}

func reachOf(pass *analysis.Pass, imported *types.Package) []string {
	var fact Reach
	pass.ImportPackageFact(imported, &fact)
	reached := slices.Clone(fact.Packages)
	if refused(imported.Path()) {
		reached = append(reached, imported.Path())
	}
	slices.Sort(reached)
	return slices.Compact(reached)
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Name() != "main" {
		var reached []string
		if refused(pass.Pkg.Path()) {
			reached = append(reached, pass.Pkg.Path())
		}
		for _, imported := range pass.Pkg.Imports() {
			reached = append(reached, reachOf(pass, imported)...)
		}
		slices.Sort(reached)
		reached = slices.Compact(reached)
		if len(reached) > 0 {
			pass.ExportPackageFact(&Reach{Packages: reached})
		}
	}

	if pass.Pkg.Path() != pgmigratePackage {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, spec := range file.Imports {
			name := pass.TypesInfo.PkgNameOf(spec)
			if name == nil {
				report.Reportf(pass, spec.Pos(), "an import of %s whose package the rule cannot read", spec.Path.Value)
				continue
			}
			imported := name.Imported()
			brought := reachOf(pass, imported)
			if len(brought) == 0 {
				continue
			}
			report.Reportf(pass, spec.Pos(), "pgmigrate imports %s, which reaches %s: every Dispatch and broker binary and its tests link pgmigrate, and a cgo build of that package links libpg_query's C parser, whose init runs in each of them; read libpg_query's JSON with go-pgquery's parser package, or put the code in a package of its own, as columnsource is",
				imported.Path(), strings.Join(brought, ", "))
		}
	}
	return nil, nil
}
