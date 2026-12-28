package specgraphimports

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:      "specgraphimports",
	Doc:       "reports an import of a non-test file of internal/dispatch/specgraph that reaches internal/dispatch/store, internal/dispatch/graphstore, internal/dispatch/api, a package below one of them, or a package of github.com/jackc/pgx",
	Run:       run,
	FactTypes: []analysis.Fact{new(Reach)},
}

const (
	module           = report.ModulePath + "/"
	specgraphPackage = module + "internal/dispatch/specgraph"
	pgx              = "github.com/jackc/pgx"
)

var refusedTrees = []string{
	module + "internal/dispatch/store",
	module + "internal/dispatch/graphstore",
	module + "internal/dispatch/api",
}

type Reach struct {
	Packages []string
}

func (*Reach) AFact() {}

func (r *Reach) String() string { return "reaches " + strings.Join(r.Packages, " ") }

func refused(path string) bool {
	if strings.HasPrefix(path, pgx) {
		return true
	}
	return slices.ContainsFunc(refusedTrees, func(tree string) bool {
		return path == tree || strings.HasPrefix(path, tree+"/")
	})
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

	if pass.Pkg.Path() != specgraphPackage {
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
			report.Reportf(pass, spec.Pos(), "specgraph imports %s, which reaches %s: specgraph is logic over bytes, which the spec-check command, Dispatch's importer and the pilot call, so it reaches no store, graphstore, api or pgx package",
				imported.Path(), strings.Join(brought, ", "))
		}
	}
	return nil, nil
}
