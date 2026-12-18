// Package changelocktakers holds the Go half of the census of the change log's lock takers
// (TestEveryTakerOfTheChangeLogLockIsListed, internal/dispatch/delivery/change_outbox_test.go):
// the keys of changeLockGoTakers, the census of that file, are exactly the takers of the lock
// among the top-level functions of the non-test files of package internal/dispatch/delivery,
// each written "<file>:<function> -> <name>" for a function whose body names queueLockChanges
// (changes.go) or the registry's take of the lock, advisorystore.LockDeliveryChangeLog.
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
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each function of package delivery whose body names queueLockChanges or
// LockDeliveryChangeLog and that changeLockGoTakers does not name, and each name of that census
// that no such function has.
var Analyzer = &analysis.Analyzer{
	Name: "changelocktakers",
	Doc:  "reports a top-level function of a non-test file of internal/dispatch/delivery whose body names queueLockChanges or the registry's take advisorystore.LockDeliveryChangeLog and that changeLockGoTakers (change_outbox_test.go) does not name as <file>:<function> -> <name>, and a name of that census no such function has",
	Run:  run,
}

const (
	// deliveryPackage is the package whose source and test files the rule reads.
	deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"
	// census is the test file's variable that names the Go takers of the lock.
	census = "changeLockGoTakers"
)

// lockNames are the names whose use in a function's body takes the change log's lock: the
// function that queues the lock, and the registry's take of it.
var lockNames = []string{"queueLockChanges", "LockDeliveryChangeLog"}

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
