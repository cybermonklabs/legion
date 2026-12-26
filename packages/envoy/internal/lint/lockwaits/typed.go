package lockwaits

import (
	"go/ast"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const storePackage = report.ModulePath + "/internal/dispatch/store"

func storeType(typ types.Type, name string) bool {
	if typ == nil {
		return false
	}
	typ = types.Unalias(typ)
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem())
	}
	named, ok := typ.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == storePackage && named.Obj().Name() == name
}

func (r *reader) statementConstructor(called *ast.CallExpr) bool {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == storePackage &&
		function.Signature().Recv() == nil && (function.Name() == "NewStatement" || function.Name() == "NewFragment")
}

func (r *reader) statementReceiver(called *ast.CallExpr) (ast.Expr, bool) {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	if !ok || function.Signature().Recv() == nil || !storeType(function.Signature().Recv().Type(), "Statement") {
		return nil, false
	}
	if !slices.Contains([]string{"Exec", "Query", "QueryRow", "ExecLockWait", "ExecLockWaitTag", "QueueLockWait", "QueueWriteLockWait", "QueueWrite"}, function.Name()) {
		return nil, false
	}
	selector, ok := ast.Unparen(called.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	selection := r.pass.TypesInfo.Selections[selector]
	if selection == nil {
		return nil, false
	}
	if selection.Kind() == types.MethodExpr {
		if len(called.Args) == 0 {
			return nil, false
		}
		return ast.Unparen(called.Args[0]), true
	}
	return ast.Unparen(selector.X), false
}

func (r *reader) typedBatchQueue(called *ast.CallExpr) bool {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	return ok && function.Name() == "Queue" && function.Signature().Recv() != nil && storeType(function.Signature().Recv().Type(), "Batch")
}

func (r *reader) helperCall(called *ast.CallExpr) bool {
	function, ok := calleeObject(r.pass.TypesInfo, called).(*types.Func)
	if !ok || function.Pkg() == nil || function.Pkg().Path() != storePackage {
		return false
	}
	receiver := function.Signature().Recv()
	if receiver == nil {
		return slices.Contains(helperNames, function.Name())
	}
	if storeType(receiver.Type(), "Statement") {
		return slices.Contains([]string{"ExecLockWait", "ExecLockWaitTag", "QueueLockWait", "QueueWriteLockWait"}, function.Name())
	}
	return storeType(receiver.Type(), "WriteBatch") && function.Name() == "QueueLockWait" ||
		storeType(receiver.Type(), "Pool") && function.Name() == "ExecLockWaitStatement"
}
