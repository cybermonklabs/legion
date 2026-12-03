// Package searchcallers holds the rule that every caller of the search's entry point is one the
// record test drives: the top-level declarations of the non-test files of package
// internal/dispatch/api that name runSearch in a selector (a call, a method value or a method
// expression) are exactly the keys of searchEntryPoints, the census of
// internal/dispatch/api/search_record_test.go, and at least one exists.
//
// runSearch stores one search record for each search it handles (search_record.go), and
// TestEverySearchEntryPointWritesOneRecord drives a search through each entry point the census
// names, from each source it lists, and holds that each stores exactly one record under that
// source. A caller of runSearch the census does not name makes searches whose records no test
// checks, and a name the census holds that calls runSearch no more drives a search that reaches
// none. The rule reports:
//
//   - a declaration that names runSearch and that the census does not name, at its first such
//     selector;
//   - a key of the census that no declaration naming runSearch has, at the key;
//   - a package whose non-test files name runSearch nowhere, at the declaration of runSearch,
//     since the rule then reads no caller;
//   - a test pass whose files declare no census, a census that is no composite literal, and a key
//     the rule cannot read as a string constant.
//
// A declaration is keyed by its function's name, a method by its own name alone, and anything
// outside a function as "a package-level declaration". A selector is matched by its name,
// runSearch, whatever it selects. The census is a test file's, so the rule is judged in the pass
// of package api whose files hold its test files, and reads the package's non-test files as the
// source; the package's plain pass reports nothing.
package searchcallers

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each declaration of package api that names runSearch and that
// searchEntryPoints does not name, each name of that census that names runSearch nowhere, and a
// package whose source names runSearch nowhere.
var Analyzer = &analysis.Analyzer{
	Name: "searchcallers",
	Doc:  "reports a top-level declaration of internal/dispatch/api that names runSearch in a selector and that searchEntryPoints (search_record_test.go) does not name, a name of that census that names runSearch nowhere, and a package whose non-test files name runSearch nowhere",
	Run:  run,
}

const (
	// apiPackage is the package whose source and test files the rule reads.
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	// census is the test file's variable that names the entry points the record test drives.
	census = "searchEntryPoints"
	// entryPoint is the name of the function whose callers the census names.
	entryPoint = "runSearch"
	// packageLevel is the name of a caller outside every function.
	packageLevel = "a package-level declaration"
)

// entry is one name the census holds, and where it holds it.
type entry struct {
	name string
	at   token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	var source []*ast.File
	tests := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = true
			continue
		}
		source = append(source, file)
	}
	if !tests {
		return nil, nil
	}
	listed, ok := censusEntries(pass)
	if !ok {
		return nil, nil
	}

	callers := map[string]token.Pos{}
	var order []string
	declared := token.NoPos
	for _, file := range source {
		for _, declaration := range file.Decls {
			name := packageLevel
			if function, isFunction := declaration.(*ast.FuncDecl); isFunction {
				name = function.Name.Name
				if name == entryPoint && !declared.IsValid() {
					declared = function.Pos()
				}
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				selector, isSelector := node.(*ast.SelectorExpr)
				if !isSelector || selector.Sel.Name != entryPoint {
					return true
				}
				if _, seen := callers[name]; !seen {
					callers[name] = selector.Pos()
					order = append(order, name)
				}
				return true
			})
		}
	}
	if len(order) == 0 {
		report.Absence(pass, declared, "the package's non-test files name %s nowhere, so %s holds no caller of it to the record test", entryPoint, census)
	}
	for _, name := range order {
		if !slices.ContainsFunc(listed, func(e entry) bool { return e.name == name }) {
			report.Reportf(pass, callers[name], "%s calls %s and %s does not name it, so no record test drives its searches: name it with the source of each search it makes, which TestEverySearchEntryPointWritesOneRecord then drives",
				name, entryPoint, census)
		}
	}
	for _, e := range listed {
		if _, calls := callers[e.name]; !calls {
			report.Reportf(pass, e.at, "%s names %s, which calls %s nowhere: drop the entry, or name the declaration that calls it now", census, e.name, entryPoint)
		}
	}
	return nil, nil
}

// censusEntries is each key of searchEntryPoints, a map literal keyed by the entry points' names.
// A census or a key in a form the rule cannot read is reported where it is, never passed over,
// and ok is false when the census is gone or is no composite literal.
func censusEntries(pass *analysis.Pass) (listed []entry, ok bool) {
	value := censusValue(pass)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package api declares %s with a value, so nothing holds the callers of %s to the entry points the record test drives", census, entryPoint)
		return nil, false
	}
	literal, isLiteral := value.(*ast.CompositeLit)
	if !isLiteral {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the entry points it names", census)
		return nil, false
	}
	for _, element := range literal.Elts {
		pair, isPair := element.(*ast.KeyValueExpr)
		if !isPair {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as an entry point's name and its sources", census)
			continue
		}
		key := pass.TypesInfo.Types[pair.Key].Value
		if key == nil || key.Kind() != constant.String {
			report.Reportf(pass, pair.Key.Pos(), "an entry of %s whose key the rule cannot read as a string constant", census)
			continue
		}
		listed = append(listed, entry{name: constant.StringVal(key), at: pair.Key.Pos()})
	}
	return listed, true
}

// censusValue is the value a file of the pass declares the package-level searchEntryPoints with,
// or nil.
func censusValue(pass *analysis.Pass) ast.Expr {
	variable, _ := pass.Pkg.Scope().Lookup(census).(*types.Var)
	if variable == nil {
		return nil
	}
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, isValue := spec.(*ast.ValueSpec)
				if !isValue || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if pass.TypesInfo.Defs[name] == variable {
						return value.Values[index]
					}
				}
			}
		}
	}
	return nil
}
