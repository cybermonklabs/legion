package storesites

import (
	"cmp"
	"fmt"
	"maps"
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
		type owningOrigin struct {
			pkg    string
			origin register.Origin
		}
		contributions := map[owningOrigin][]register.Location{}
		for _, pkg := range closure.Packages {
			for _, contribution := range pkg.Contributions {
				owner := owningOrigin{contribution.Source.Package, contribution.Source.Origin}
				contributions[owner] = append(contributions[owner], contribution.Locations...)
			}
		}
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
				indexed := register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI, NativeCalls: site.NativeCalls}
				owner := owningOrigin{pkg.Path, site.Origin}
				indexed.Runtime = executionUnique(contributions[owner])
				slices.SortFunc(indexed.Runtime, func(a, b register.Location) int { return cmp.Compare(executionKey(a), executionKey(b)) })
				for _, matched := range matches[i] {
					indexed.Keys = append(indexed.Keys, entries[matched].SiteKey)
				}
				index.Sites = append(index.Sites, indexed)
			}
		}
		implementations := executionInterfaceImplementations(relations)
		index.Calls = resolvedExecutionCalls(index.Calls, implementations, pass.Pkg.Path())
		slices.SortFunc(index.Calls, func(a, b register.Call) int { return cmp.Compare(executionKey(a), executionKey(b)) })
		index.Calls = executionUnique(index.Calls)
		for i := range index.Sites {
			for j := range index.Sites[i].Runtime {
				location := &index.Sites[i].Runtime[j]
				location.Root = pass.Pkg.Path()
				location.Edges = resolvedExecutionCalls(location.Edges, implementations, pass.Pkg.Path())
			}
		}
		return index, nil
	}
	return analyzer
}

func resolvedExecutionCalls(calls []register.Call, implementations map[register.Source][]register.Source, root string) []register.Call {
	calls = slices.Clone(calls)
	for i := range calls {
		call := &calls[i]
		call.Root = root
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

// ComposeIndexes combines per-root semantic indexes without losing root-specific execution witnesses.
func ComposeIndexes(selection register.Selection, parts []*register.Index) (*register.Index, error) {
	index := &register.Index{Version: register.IndexVersion, Selection: selection}
	packages := map[string][]register.IndexedSite{}
	for _, part := range parts {
		if part == nil {
			return nil, fmt.Errorf("semantic index root returned no index")
		}
		if part.Version != register.IndexVersion {
			return nil, fmt.Errorf("semantic index root version %q does not match %q", part.Version, register.IndexVersion)
		}
		incoming := map[string][]register.IndexedSite{}
		for _, pkg := range part.Packages {
			incoming[pkg] = nil
		}
		for _, site := range part.Sites {
			incoming[site.Package] = append(incoming[site.Package], site)
		}
		for _, pkg := range slices.Sorted(maps.Keys(incoming)) {
			sites := incoming[pkg]
			held, exists := packages[pkg]
			if !exists {
				held = slices.Clone(sites)
				for i := range held {
					held[i].Runtime = slices.Clone(held[i].Runtime)
				}
				packages[pkg] = held
				continue
			}
			if len(held) != len(sites) {
				return nil, fmt.Errorf("semantic index obligation count mismatch across roots for %s", pkg)
			}
			for i, site := range sites {
				before, after := held[i], site
				before.Runtime, after.Runtime = nil, nil
				if !reflect.DeepEqual(before, after) {
					return nil, fmt.Errorf("semantic index obligation mismatch across roots for %s %s %s at %s:%d:%d",
						site.Package, site.Function, site.Call, site.Origin.Path, site.Origin.Line, site.Origin.Column)
				}
				held[i].Runtime = append(held[i].Runtime, site.Runtime...)
			}
		}
		index.Calls = append(index.Calls, part.Calls...)
	}
	index.Packages = slices.Sorted(maps.Keys(packages))
	for _, pkg := range index.Packages {
		for _, site := range packages[pkg] {
			site.Runtime = executionUnique(site.Runtime)
			slices.SortFunc(site.Runtime, func(a, b register.Location) int { return cmp.Compare(executionKey(a), executionKey(b)) })
			index.Sites = append(index.Sites, site)
		}
	}
	index.Calls = executionUnique(index.Calls)
	slices.SortFunc(index.Calls, func(a, b register.Call) int { return cmp.Compare(executionKey(a), executionKey(b)) })
	return index, nil
}
