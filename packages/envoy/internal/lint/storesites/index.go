package storesites

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func obligations(sites []Site) []register.Obligation {
	out := make([]register.Obligation, len(sites))
	for i, site := range sites {
		out[i] = register.Obligation{Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Role: site.Role, Origin: site.Origin}
	}
	return out
}

// OriginalDeclarationNames returns register owner names from selected original non-test files.
func OriginalDeclarationNames(files []*ast.File) []string {
	var names []string
	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				names = append(names, functionName(decl))
			case *ast.GenDecl:
				if decl.Tok == token.VAR {
					names = append(names, packageLevel)
				}
			}
		}
	}
	return names
}

// IndexAnalyzer judges the no-tag sources and returns their matched original origins at each root.
func IndexAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	return indexAnalyzer(list, roots, false)
}

// SelectedOriginalIndexAnalyzer judges every selected non-test original source at each root.
// Entries for declarations excluded by this selection remain eligible in another selection.
// Generated sources must not be passed to this analyzer.
func SelectedOriginalIndexAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	return indexAnalyzer(list, roots, true)
}

func indexAnalyzer(list register.List, roots []string, selectedOriginals bool) *analysis.Analyzer {
	analyzer := newAnalyzerForSources(list, roots, selectedOriginals)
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
		var bindings []typeBinding
		for _, pkg := range closure.Packages {
			index.Packages = append(index.Packages, pkg.Path)
			index.Entries = append(index.Entries, pkg.Entries...)
			bindings = append(bindings, pkg.Bindings...)
			var entries []register.Site
			for _, entry := range list.Sites {
				if entry.Package == pkg.Path {
					entries = append(entries, entry)
				}
			}
			matches, _, _ := register.Match(obligations(pkg.Sites), entries)
			for i, site := range pkg.Sites {
				var keys []register.SiteKey
				for _, matched := range matches[i] {
					keys = append(keys, entries[matched].SiteKey)
				}
				for _, native := range site.Natives {
					index.Sites = append(index.Sites, register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin,
						Keys: keys, Verbs: native.Verbs, Role: site.Role, NativeAPI: native.API, NativeCalls: native.Calls})
				}
			}
		}
		root := register.RootDescriptor{Root: pass.Pkg.Path(), Packages: slices.Clone(index.Packages)}
		root.Interfaces = interfaceWiring(bindings)
		index.Roots = []register.RootDescriptor{root}
		return index, nil
	}
	return analyzer
}

// ComposeIndexes combines original descriptors while keeping each root's typed wiring separate.
func ComposeIndexes(selection register.Selection, parts []*register.Index) (*register.Index, error) {
	index := &register.Index{Version: register.IndexVersion, Selection: selection}
	type descriptors struct {
		sites   []register.IndexedSite
		entries []register.HelperEntry
	}
	packages := map[string]descriptors{}
	roots := map[string]bool{}
	for _, part := range parts {
		if part == nil {
			return nil, fmt.Errorf("semantic index root returned no index")
		}
		if part.Version != register.IndexVersion {
			return nil, fmt.Errorf("semantic index root version %q does not match %q", part.Version, register.IndexVersion)
		}
		incoming := map[string]descriptors{}
		for _, pkg := range part.Packages {
			incoming[pkg] = descriptors{}
		}
		for _, site := range part.Sites {
			pkg := incoming[site.Package]
			pkg.sites = append(pkg.sites, site)
			incoming[site.Package] = pkg
		}
		for _, entry := range part.Entries {
			pkg := incoming[entry.Source.Package]
			pkg.entries = append(pkg.entries, entry)
			incoming[entry.Source.Package] = pkg
		}
		for _, path := range slices.Sorted(maps.Keys(incoming)) {
			pkg := incoming[path]
			if held, exists := packages[path]; exists {
				if !reflect.DeepEqual(held.sites, pkg.sites) {
					return nil, fmt.Errorf("semantic index obligation mismatch across roots for %s", path)
				}
				if !reflect.DeepEqual(held.entries, pkg.entries) {
					return nil, fmt.Errorf("semantic index helper entry mismatch across roots for %s", path)
				}
			} else {
				packages[path] = descriptors{sites: slices.Clone(pkg.sites), entries: slices.Clone(pkg.entries)}
			}
		}
		for _, root := range part.Roots {
			if root.Root == "" || roots[root.Root] {
				return nil, fmt.Errorf("semantic index has an empty or duplicate root %q", root.Root)
			}
			roots[root.Root] = true
			index.Roots = append(index.Roots, root)
		}
	}
	index.Packages = slices.Sorted(maps.Keys(packages))
	for _, path := range index.Packages {
		index.Sites = append(index.Sites, packages[path].sites...)
		index.Entries = append(index.Entries, packages[path].entries...)
	}
	slices.SortFunc(index.Roots, func(a, b register.RootDescriptor) int { return cmp.Compare(a.Root, b.Root) })
	return index, nil
}
