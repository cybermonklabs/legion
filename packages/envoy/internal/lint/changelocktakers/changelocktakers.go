// Package changelocktakers holds the Go half of the census of the change log's lock takers
// (TestEveryTakerOfTheChangeLogLockIsListed, internal/dispatch/delivery/change_outbox_test.go):
// the keys of changeLockGoTakers, the census of that file, are exactly the takers of the lock
// among the top-level functions of the non-test files of package internal/dispatch/delivery,
// each written "<file>:<function> -> <name>" for a function whose body names queueLockChanges or
// lockChangesStatement (changes.go).
//
// The change log's lock, pg_advisory_xact_lock(6900, 0), orders each writer of a delivery change
// against the drain and every reader's cursor, and the lock order tests drive each taker the
// census names with the test it names beside it, so a taker the census leaves out takes the lock
// in an order no test holds. The rule reports:
//
//   - each taker the census does not name, at its function's declaration;
//   - each key of the census that no taker has, at the key;
//   - a test pass whose files declare no census, a census that is no composite literal, and a key
//     the rule cannot read as a string constant.
//
// A file is named by its base name, a method by its own name alone, and a function names one of
// the two where an identifier of its body, a function literal's among them, has that name. The
// census is a test file's, so the rule is judged in the pass of package delivery whose files hold
// its test files; the package's plain pass reports nothing. The Postgres half of the test, which
// reads the SQL functions and triggers that take the lock, stays a test.
package changelocktakers

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each function of package delivery whose body names queueLockChanges or
// lockChangesStatement and that changeLockGoTakers does not name, and each name of that census
// that no such function has.
var Analyzer = &analysis.Analyzer{
	Name: "changelocktakers",
	Doc:  "reports a top-level function of internal/dispatch/delivery whose body names queueLockChanges or lockChangesStatement and that changeLockGoTakers (change_outbox_test.go) does not name as <file>:<function> -> <name>, and a name of that census no such function has",
	Run:  run,
}

const (
	// deliveryPackage is the package whose source and test files the rule reads.
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	// census is the test file's variable that names the Go takers of the lock.
	census = "changeLockGoTakers"
)

// lockNames are the names whose use in a function's body takes the change log's lock: the
// function that queues the lock, and the statement that takes it.
var lockNames = []string{"queueLockChanges", "lockChangesStatement"}

// entry is one taker the census names, and where it names it.
type entry struct {
	taker string
	at    token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != deliveryPackage {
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

	takers := map[string]token.Pos{}
	var order []string
	for _, file := range source {
		name := filepath.Base(pass.Fset.File(file.Pos()).Name())
		for _, declaration := range file.Decls {
			function, isFunction := declaration.(*ast.FuncDecl)
			if !isFunction || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				identifier, isIdentifier := node.(*ast.Ident)
				if !isIdentifier || !slices.Contains(lockNames, identifier.Name) {
					return true
				}
				taker := fmt.Sprintf("%s:%s -> %s", name, function.Name.Name, identifier.Name)
				if _, seen := takers[taker]; !seen {
					takers[taker] = function.Pos()
					order = append(order, taker)
				}
				return true
			})
		}
	}
	for _, taker := range order {
		if !slices.ContainsFunc(listed, func(e entry) bool { return e.taker == taker }) {
			report.Reportf(pass, takers[taker], "%s takes the change log's lock and %s does not name it: add it with the test that drives the lock it takes, so the lock order tests cover each taker",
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

// censusEntries is each key of changeLockGoTakers, a map literal keyed by the takers. A census or
// a key in a form the rule cannot read is reported where it is, never passed over, and ok is
// false when the census is gone or is no composite literal.
func censusEntries(pass *analysis.Pass) (listed []entry, ok bool) {
	value := censusValue(pass)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package delivery declares %s with a value, so nothing holds the functions that take the change log's lock to the lock order tests", census)
		return nil, false
	}
	literal, isLiteral := value.(*ast.CompositeLit)
	if !isLiteral {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the takers it names", census)
		return nil, false
	}
	for _, element := range literal.Elts {
		pair, isPair := element.(*ast.KeyValueExpr)
		if !isPair {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a taker and the test that drives it", census)
			continue
		}
		key := pass.TypesInfo.Types[pair.Key].Value
		if key == nil || key.Kind() != constant.String {
			report.Reportf(pass, pair.Key.Pos(), "an entry of %s whose key the rule cannot read as a string constant", census)
			continue
		}
		listed = append(listed, entry{taker: constant.StringVal(key), at: pair.Key.Pos()})
	}
	return listed, true
}

// censusValue is the value a file of the pass declares the package-level changeLockGoTakers
// with, or nil.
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
