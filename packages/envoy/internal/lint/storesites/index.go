package storesites

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func obligations(sites []Site) []register.Obligation {
	out := make([]register.Obligation, len(sites))
	for i, site := range sites {
		out[i] = register.Obligation{Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Origin: site.Origin, Runtime: site.Runtime}
	}
	return out
}

// IndexAnalyzer runs the register rule and returns its exact matched source origins at each root.
func IndexAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	analyzer := newAnalyzer(list, roots)
	judge := analyzer.Run
	analyzer.ResultType = reflect.TypeFor[*register.Index]()
	analyzer.Run = func(pass *analysis.Pass) (any, error) {
		if _, err := judge(pass); err != nil {
			return (*register.Index)(nil), err
		}
		if !slices.Contains(roots, pass.Pkg.Path()) {
			return (*register.Index)(nil), nil
		}
		index := &register.Index{Version: register.IndexVersion}
		closure := pass.ResultOf[analyzer.Requires[0]].(*census)
		for _, pkg := range closure.Packages {
			index.Packages = append(index.Packages, pkg.Path)
			var entries []register.Site
			for _, entry := range list.Sites {
				if entry.Package == pkg.Path {
					entries = append(entries, entry)
				}
			}
			matches, _ := register.Match(obligations(pkg.Sites), entries)
			for i, site := range pkg.Sites {
				indexed := register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin, Runtime: site.Runtime}
				for _, matched := range matches[i] {
					indexed.Keys = append(indexed.Keys, entries[matched].SiteKey)
				}
				index.Sites = append(index.Sites, indexed)
			}
		}
		return index, nil
	}
	return analyzer
}

func (f *finder) runtimeLocations(files []*ast.File) map[token.Pos][]register.Location {
	locations := map[token.Pos][]register.Location{}
	record := func(pos token.Pos, location register.Location) {
		if !slices.Contains(locations[pos], location) {
			locations[pos] = append(locations[pos], location)
		}
	}
	bindings := map[types.Object][]ast.Expr{}
	bind := func(lhs, rhs []ast.Expr) {
		if len(lhs) != len(rhs) {
			return
		}
		for i, left := range lhs {
			id, ok := left.(*ast.Ident)
			if !ok {
				continue
			}
			object := f.pass.TypesInfo.ObjectOf(id)
			if object == nil {
				continue
			}
			bindings[object] = append(bindings[object], rhs[i])
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				bind(node.Lhs, node.Rhs)
			case *ast.ValueSpec:
				left := make([]ast.Expr, len(node.Names))
				for i, name := range node.Names {
					left[i] = name
				}
				bind(left, node.Values)
			}
			return true
		})
	}
	var origins func(ast.Expr, map[types.Object]bool) []token.Pos
	origins = func(expr ast.Expr, visiting map[types.Object]bool) []token.Pos {
		switch expr := ast.Unparen(expr).(type) {
		case *ast.Ident:
			object := f.pass.TypesInfo.ObjectOf(expr)
			if _, ok := object.(*types.Func); ok {
				return []token.Pos{expr.Pos()}
			}
			if visiting[object] {
				return nil
			}
			visiting[object] = true
			defer delete(visiting, object)
			var out []token.Pos
			for _, value := range bindings[object] {
				out = append(out, origins(value, visiting)...)
			}
			return out
		case *ast.SelectorExpr:
			if _, ok := f.pass.TypesInfo.Uses[expr.Sel].(*types.Func); ok {
				return []token.Pos{expr.Sel.Pos()}
			}
		case *ast.IndexExpr:
			return origins(expr.X, visiting)
		case *ast.IndexListExpr:
			return origins(expr.X, visiting)
		}
		return nil
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				at, _ := report.SiteOf(f.pass, node.Lparen)
				location := register.Location{Path: at.Path, Line: at.Line, EndLine: at.Line}
				record(node.Lparen, location)
				for _, expr := range append([]ast.Expr{node.Fun}, node.Args...) {
					for _, origin := range origins(expr, map[types.Object]bool{}) {
						record(origin, location)
					}
				}
			case *ast.Ident:
				if _, ok := f.pass.TypesInfo.Uses[node].(*types.Func); ok {
					at, _ := report.SiteOf(f.pass, node.Pos())
					record(node.Pos(), register.Location{Path: at.Path, Line: at.Line, EndLine: at.Line})
				}
			}
			return true
		})
	}
	return locations
}
