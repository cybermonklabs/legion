package keyedwrite

import (
	"go/ast"
	"go/constant"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// The package, function and types the stop at waitForOwnerRow (Stops) rests on.
const (
	storePackage        = report.ModulePath + "/internal/dispatch/store"
	rowWait             = "waitForOwnerRow"
	storeOwnerRowLock   = storePackage + ".ownerRowLock"
	storeOwnerLockLevel = storePackage + ".ownerLockLevel"
	pgxBatch            = "github.com/jackc/pgx/v5.Batch"
)

// reportRowWait holds the stop at store.waitForOwnerRow to its reason, in package store's own
// pass: the function's one bare pool statement is a SendBatch, and every statement it queues on a
// batch is SQL the rule reads as no write (Writes), or the row's own statement
// (ownerRowLock.statement). Package store gives that field only a level's row lock
// (ownerLockLevel.rowLocks) or another row's statement, in a keyed literal and never by
// assignment, and gives a level its row locks only in its literal, each SQL the rule reads as no
// write. Each break of the reason is reported where it is; a store with no waitForOwnerRow leaves
// the stop to the census's report of a function that is gone.
func reportRowWait(pass *analysis.Pass) {
	var files []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
		}
	}
	var wait *ast.FuncDecl
	for _, file := range files {
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == rowWait && function.Body != nil {
				wait = function
			}
		}
	}
	if wait == nil {
		return
	}
	sends, rows := 0, 0
	ast.Inspect(wait.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		method, receiver := methodOf(pass, call)
		switch {
		case method == nil:
		case slices.Contains(PoolStatementReceivers, receiver):
			sends++
			if method.Name() != "SendBatch" {
				report.Reportf(pass, call.Pos(), "store.%s makes a bare %s.%s, which the stop at it (keyedwrite.Stops) does not name: its reason holds only one SendBatch of a row lock", rowWait, receiver, method.Name())
			}
		case receiver == pgxBatch && method.Name() == "Queue" && len(call.Args) > 0:
			switch {
			case fieldOf(pass, call.Args[0]) == storeOwnerRowLock+".statement":
				rows++
			case !readsNoWrite(pass, call.Args[0]):
				report.Reportf(pass, call.Args[0].Pos(), "store.%s queues a statement the rule cannot read as no write, and it is not the row's statement (ownerRowLock.statement): the stop at it (keyedwrite.Stops) holds that it writes no row", rowWait)
			}
		}
		return true
	})
	if sends != 1 || rows != 1 {
		report.Reportf(pass, wait.Pos(), "store.%s makes %d bare pool statements and queues the row's statement %d times, where the stop at it (keyedwrite.Stops) names one SendBatch of one row lock", rowWait, sends, rows)
	}
	levelLocks := 0
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CompositeLit:
				kind := namedType(pass.TypesInfo.TypeOf(node))
				if kind != storeOwnerRowLock && kind != storeOwnerLockLevel {
					return true
				}
				for _, element := range node.Elts {
					pair, keyed := element.(*ast.KeyValueExpr)
					if !keyed {
						report.Reportf(pass, element.Pos(), "a literal of %s sets its fields by position, so the rule cannot tell its row lock: key its fields", kind)
						break
					}
					key, _ := pair.Key.(*ast.Ident)
					switch {
					case key == nil:
					case kind == storeOwnerRowLock && key.Name == "statement":
						index, isIndex := ast.Unparen(pair.Value).(*ast.IndexExpr)
						if fieldOf(pass, pair.Value) != storeOwnerRowLock+".statement" && (!isIndex || fieldOf(pass, index.X) != storeOwnerLockLevel+".rowLocks") {
							report.Reportf(pass, pair.Value.Pos(), "a row's statement is set from neither a level's row lock (ownerLockLevel.rowLocks) nor another row's statement, so the rule cannot hold store.%s's batch to no write", rowWait)
						}
					case kind == storeOwnerLockLevel && key.Name == "rowLocks":
						locks, isLiteral := ast.Unparen(pair.Value).(*ast.CompositeLit)
						if !isLiteral {
							report.Reportf(pass, pair.Value.Pos(), "a level's row locks are no literal the rule reads, so the rule cannot hold store.%s's batch to no write", rowWait)
							break
						}
						for _, lock := range locks.Elts {
							levelLocks++
							entry, isEntry := lock.(*ast.KeyValueExpr)
							if !isEntry || !readsNoWrite(pass, entry.Value) {
								report.Reportf(pass, lock.Pos(), "a level's row lock the rule cannot read as no write, which store.%s sends as the row's statement", rowWait)
							}
						}
					}
				}
			case *ast.AssignStmt:
				for _, target := range node.Lhs {
					target = ast.Unparen(target)
					if index, isIndex := target.(*ast.IndexExpr); isIndex {
						target = ast.Unparen(index.X)
					}
					if field := fieldOf(pass, target); field == storeOwnerRowLock+".statement" || field == storeOwnerLockLevel+".rowLocks" {
						report.Reportf(pass, node.Pos(), "a row's statement or a level's row locks are assigned outside their literal, so the rule cannot hold store.%s's batch to no write", rowWait)
					}
				}
			}
			return true
		})
	}
	if levelLocks == 0 {
		report.Reportf(pass, wait.Pos(), "the rule reads no level's row locks (ownerLockLevel.rowLocks) in package store, so it cannot hold store.%s's batch to no write", rowWait)
	}
}

// methodOf is the method call selects and its receiver's type, by its package's path and its
// name, or nil where call selects no method of a named type.
func methodOf(pass *analysis.Pass, call *ast.CallExpr) (*types.Func, string) {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() != types.MethodVal {
		return nil, ""
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return nil, ""
	}
	return method, namedType(selection.Recv())
}

// fieldOf is the struct field expression selects, by its struct's package path and name and the
// field's name, or "" where it selects no field of a named struct.
func fieldOf(pass *analysis.Pass, expression ast.Expr) string {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return ""
	}
	owner := namedType(selection.Recv())
	if owner == "" {
		return ""
	}
	return owner + "." + selection.Obj().Name()
}

// namedType is the package path and name of the named type t is or points at, and "" for any
// other type.
func namedType(t types.Type) string {
	if pointer, isPointer := t.(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

// readsNoWrite reports whether expression is a constant string the rule reads as no write.
func readsNoWrite(pass *analysis.Pass, expression ast.Expr) bool {
	value := pass.TypesInfo.Types[expression].Value
	return value != nil && value.Kind() == constant.String && !Writes(sqltext.Collapse(constant.StringVal(value)))
}
