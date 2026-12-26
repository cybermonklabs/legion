package changelocktakers

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:      "changelocktakers",
	Doc:       "reports delivery and owner-store change-log lock takers absent from the delivery behavioral test registry, and stale entries in that registry",
	Run:       run,
	FactTypes: []analysis.Fact{new(storeTakers)},
}

const (
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	storePackage    = deliveryPackage + "/deliverystore"
	census          = "changeLockGoTakers"
)

var lockNames = []string{"queueLockChanges", "lockChangesStatement", "QueueLockChanges", "lockChanges"}

type entry struct {
	taker string
	at    token.Pos
}

type storeTakers struct {
	Names []string
}

func (*storeTakers) AFact() {}

func run(pass *analysis.Pass) (any, error) {
	path := pass.Pkg.Path()
	if path != deliveryPackage && path != storePackage {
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
	takers := lockTakers(pass, source, "")
	if path == storePackage {
		names := make([]string, 0, len(takers))
		for name := range takers {
			names = append(names, "deliverystore/"+name)
		}
		slices.Sort(names)
		pass.ExportPackageFact(&storeTakers{Names: names})
		return nil, nil
	}
	if !tests {
		return nil, nil
	}
	listed, ok := censusEntries(pass)
	if !ok {
		return nil, nil
	}

	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() != storePackage {
			continue
		}
		var fact storeTakers
		if !pass.ImportPackageFact(imported, &fact) {
			report.Absence(pass, token.NoPos, "the change-log lock rule cannot read the owner-store lock takers")
			return nil, nil
		}
		for _, name := range fact.Names {
			takers[name] = token.NoPos
		}
	}
	order := make([]string, 0, len(takers))
	for name := range takers {
		order = append(order, name)
	}
	slices.Sort(order)
	for _, taker := range order {
		if !slices.ContainsFunc(listed, func(e entry) bool { return e.taker == taker }) {
			report.Absence(pass, takers[taker], "%s takes the change log's lock and %s does not name it: add it with the test that drives the lock it takes, so the lock order tests cover each taker",
				taker, census)
		}
	}
	for _, e := range listed {
		if _, found := takers[e.taker]; !found {
			report.Reportf(pass, e.at, "%s names %s, which no function of the package's non-test files takes the change log's lock as: drop the entry, or name the taker as it is now",
				census, e.taker)
		}
	}
	return nil, nil
}

func lockTakers(pass *analysis.Pass, files []*ast.File, prefix string) map[string]token.Pos {
	takers := map[string]token.Pos{}
	for _, file := range files {
		name := filepath.Base(pass.Fset.File(file.Pos()).Name())
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				identifier, ok := node.(*ast.Ident)
				if ok && slices.Contains(lockNames, identifier.Name) {
					key := fmt.Sprintf("%s%s:%s -> %s", prefix, name, function.Name.Name, identifier.Name)
					takers[key] = function.Pos()
				}
				return true
			})
		}
	}
	return takers
}

func censusEntries(pass *analysis.Pass) (listed []entry, ok bool) {
	value := astread.Value(pass.Files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package delivery declares %s with a value, so nothing holds the functions that take the change log's lock to the lock order tests", census)
		return nil, false
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the takers it names")
	if !isLiteral {
		return nil, false
	}
	for _, key := range astread.Keys(pass, literal, census, "a taker and the test that drives it") {
		listed = append(listed, entry{taker: key.Name, at: key.At})
	}
	return listed, true
}
