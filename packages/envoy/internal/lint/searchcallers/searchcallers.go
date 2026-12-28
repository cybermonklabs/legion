package searchcallers

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/astread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "searchcallers",
	Doc:  "reports a top-level declaration of a non-test file of internal/dispatch/api that names runSearch in a selector and that searchEntryPoints (search_record_test.go) does not name, a name of that census that names runSearch nowhere, and a package whose non-test files name runSearch nowhere",
	Run:  run,
}

const (
	apiPackage   = routes.APIPackage
	census       = "searchEntryPoints"
	entryPoint   = "runSearch"
	packageLevel = "a package-level declaration"
)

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

func censusEntries(pass *analysis.Pass) (listed []entry, ok bool) {
	value := astread.Value(pass.Files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package api declares %s with a value, so nothing holds the callers of %s to the entry points the record test drives", census, entryPoint)
		return nil, false
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the entry points it names")
	if !isLiteral {
		return nil, false
	}
	for _, key := range astread.Keys(pass, literal, census, "an entry point's name and its sources") {
		listed = append(listed, entry{name: key.Name, at: key.At})
	}
	return listed, true
}
