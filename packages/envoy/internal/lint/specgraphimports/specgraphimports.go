// Package specgraphimports holds the rule that package internal/dispatch/specgraph reaches no store:
// no package its non-test files import, directly or through the packages those import, is
// internal/dispatch/store, internal/dispatch/graphstore or internal/dispatch/api, or a package
// below one of them, or a package of github.com/jackc/pgx.
//
// specgraph is logic over bytes and values (internal/dispatch/specgraph/doc.go): the spec-check
// command, Dispatch's importer and the pilot all call its rules, and none of them may need a store,
// a route or a database to do so. The import graph its tests add is no part of what those callers
// link, so it is not read.
//
// A pass sees only the packages its files import, so every package of the build but a main
// package, which nothing imports, exports, as a package fact, the refused packages it reaches
// (Reach): itself where it is one, and those its imports reach. The pass of specgraph reads the
// fact of each package a non-test file imports and reports that import, naming the refused
// packages it brings in.
package specgraphimports

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each import of a non-test file of specgraph through which it reaches a store,
// graphstore, api or pgx package, and exports each package's reach of those packages as a fact.
var Analyzer = &analysis.Analyzer{
	Name:      "specgraphimports",
	Doc:       "reports an import of a non-test file of internal/dispatch/specgraph that reaches internal/dispatch/store, internal/dispatch/graphstore, internal/dispatch/api, a package below one of them, or a package of github.com/jackc/pgx",
	Run:       run,
	FactTypes: []analysis.Fact{new(Reach)},
}

const (
	// module is the prefix of every import path of this module.
	module = "github.com/sjawhar/envoy/"
	// specgraphPackage is the package whose imports the rule judges.
	specgraphPackage = module + "internal/dispatch/specgraph"
	// pgx is the prefix of every package of the database driver.
	pgx = "github.com/jackc/pgx"
)

// refusedTrees are the packages specgraph may not reach, each with the packages below it.
var refusedTrees = []string{
	module + "internal/dispatch/store",
	module + "internal/dispatch/graphstore",
	module + "internal/dispatch/api",
}

// Reach is the refused packages a package reaches through its imports, itself among them where it
// is one, sorted, so the fact encodes the same bytes on every run.
type Reach struct {
	Packages []string
}

// AFact marks Reach as a fact.
func (*Reach) AFact() {}

func (r *Reach) String() string { return "reaches " + strings.Join(r.Packages, " ") }

// refused is whether the package path is one specgraph may not reach.
func refused(path string) bool {
	if strings.HasPrefix(path, pgx) {
		return true
	}
	return slices.ContainsFunc(refusedTrees, func(tree string) bool {
		return path == tree || strings.HasPrefix(path, tree+"/")
	})
}

// reachOf is the refused packages the package imported reaches, sorted: itself where it is one,
// and those its fact names.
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
	// No package imports a main package, a test's generated one among them, so its reach serves
	// no pass and it exports none.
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
