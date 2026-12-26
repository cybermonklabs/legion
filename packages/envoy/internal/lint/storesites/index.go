package storesites

import (
	"cmp"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func obligations(sites []Site) []register.Obligation {
	out := make([]register.Obligation, len(sites))
	for i, site := range sites {
		out[i] = register.Obligation{Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI, NativeCalls: site.NativeCalls, Origin: site.Origin, Runtime: site.Runtime}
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
		var relations []executionImplementation
		for _, pkg := range closure.Packages {
			relations = append(relations, pkg.Implementations...)
			index.Packages = append(index.Packages, pkg.Path)
			index.Calls = append(index.Calls, pkg.Calls...)
			var entries []register.Site
			for _, entry := range list.Sites {
				if entry.Package == pkg.Path {
					entries = append(entries, entry)
				}
			}
			matches, _, _ := register.Match(obligations(pkg.Sites), entries)
			for i, site := range pkg.Sites {
				indexed := register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin, Runtime: site.Runtime, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI, NativeCalls: site.NativeCalls}
				for _, matched := range matches[i] {
					indexed.Keys = append(indexed.Keys, entries[matched].SiteKey)
				}
				index.Sites = append(index.Sites, indexed)
			}
		}
		implementations := executionInterfaceImplementations(relations)
		index.Calls = resolvedExecutionCalls(index.Calls, implementations)
		for i := range index.Sites {
			index.Sites[i].Runtime = slices.Clone(index.Sites[i].Runtime)
			for j := range index.Sites[i].Runtime {
				location := &index.Sites[i].Runtime[j]
				location.Edges = resolvedExecutionCalls(location.Edges, implementations)
			}
		}
		return index, nil
	}
	return analyzer
}

func resolvedExecutionCalls(calls []register.Call, implementations map[register.Source][]register.Source) []register.Call {
	calls = slices.Clone(calls)
	for i := range calls {
		call := &calls[i]
		call.Implementations = slices.Clone(call.Implementations)
		for _, source := range implementations[register.Source{Package: call.Package, Function: call.Function}] {
			if !slices.Contains(call.Implementations, source) {
				call.Implementations = append(call.Implementations, source)
			}
		}
		slices.SortFunc(call.Implementations, func(a, b register.Source) int {
			return cmp.Or(
				cmp.Compare(a.Package, b.Package),
				cmp.Compare(a.Function, b.Function),
				cmp.Compare(a.Origin.Path, b.Origin.Path),
				cmp.Compare(a.Origin.Line, b.Origin.Line),
				cmp.Compare(a.Origin.Column, b.Origin.Column),
			)
		})
	}
	return calls
}
