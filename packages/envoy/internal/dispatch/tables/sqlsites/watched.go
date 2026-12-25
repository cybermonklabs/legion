package sqlsites

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/types/typeutil"
)

const (
	pgxPath    = "github.com/jackc/pgx/v5"
	poolPath   = pgxPath + "/pgxpool"
	pgconnPath = pgxPath + "/pgconn"
	storePath  = "github.com/sjawhar/envoy/internal/dispatch/store"
)

type typeName struct{ pkg, name string }

type argumentKind uint8

const (
	statementArg argumentKind = iota
	identifierArg
	batchArg
)

type watchedArg struct {
	kind  argumentKind
	index int
}

var runners = map[string]watchedArg{
	"Exec": {statementArg, 1}, "Query": {statementArg, 1}, "QueryRow": {statementArg, 1},
	"SendBatch": {batchArg, 1}, "CopyFrom": {identifierArg, 1},
}

// Acquire and AcquireFunc don't take SQL. Calls on the *pgxpool.Conn they hand
// out are checked in their own right, including calls inside the callback.
// That includes SQL calls reached via PgConn() and StartPipeline().
var watchedTypes = map[typeName]map[string]watchedArg{
	{storePath, "Pool"}:       runners,
	{storePath, "WriteBatch"}: {"Queue": {statementArg, 1}, "QueueBuilt": {statementArg, 1}, "QueueLockWait": {statementArg, 1}},
	{pgxPath, "Tx"}:           {"Prepare": {statementArg, 2}},
	{pgxPath, "Conn"}:         {"Prepare": {statementArg, 2}},
	{pgxPath, "Batch"}:        {"Queue": {statementArg, 0}},
	{poolPath, "Pool"}:        runners,
	{poolPath, "Conn"}:        runners,
	{pgconnPath, "Batch"}:     {"ExecParams": {statementArg, 0}},
	{pgconnPath, "PgConn"}: {
		"Exec":       {statementArg, 1},
		"ExecParams": {statementArg, 1},
		"Prepare":    {statementArg, 2},
		"CopyFrom":   {statementArg, 2},
		"CopyTo":     {statementArg, 2},
		"ExecBatch":  {batchArg, 1},
	},
	{pgconnPath, "Pipeline"}: {
		"SendQueryParams": {statementArg, 0},
		"SendPrepare":     {statementArg, 1},
	},
}

func qualifiedType(typ types.Type) typeName {
	typ = types.Unalias(typ)
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(ptr.Elem())
	}
	if n, ok := typ.(*types.Named); ok && n.Obj().Pkg() != nil {
		return typeName{n.Obj().Pkg().Path(), n.Obj().Name()}
	}
	return typeName{}
}

func watchedMethod(recv types.Type, name string, sig *types.Signature) (watchedArg, bool) {
	id := qualifiedType(recv)
	if arg, ok := watchedTypes[id][name]; ok {
		return arg, true
	}
	if id == (typeName{pgxPath, "Conn"}) || id == (typeName{pgxPath, "Tx"}) {
		arg, ok := runners[name]
		return arg, ok
	}
	if !types.IsInterface(recv) || (name != "Exec" && name != "Query" && name != "QueryRow") ||
		!sig.Variadic() || sig.Params().Len() != 3 {
		return watchedArg{}, false
	}
	param := sig.Params()
	_, contextNamed := types.Unalias(param.At(0).Type()).(*types.Named)
	args, slice := types.Unalias(param.At(2).Type()).(*types.Slice)
	if contextNamed && qualifiedType(param.At(0).Type()) == (typeName{"context", "Context"}) &&
		types.Identical(param.At(1).Type(), types.Typ[types.String]) &&
		slice && types.Identical(args.Elem(), types.Universe.Lookup("any").Type()) {
		return watchedArg{statementArg, 1}, true
	}
	return watchedArg{}, false
}

func watchedCall(info *types.Info, call *ast.CallExpr) (watchedArg, bool) {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[sel]; selection != nil {
			return watchedSelection(selection)
		}
	}
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return watchedArg{}, false
	}
	sig := fn.Signature()
	if sig.Recv() == nil {
		return watchedArg{statementArg, 2}, fn.Pkg() != nil && fn.Pkg().Path() == storePath && (fn.Name() == "QueueExec" || fn.Name() == "QueueLockWait")
	}
	return watchedMethod(sig.Recv().Type(), fn.Name(), sig)
}

func watchedSelection(selection *types.Selection) (watchedArg, bool) {
	if selection == nil || selection.Kind() == types.FieldVal {
		return watchedArg{}, false
	}
	fn := selection.Obj().(*types.Func)
	sig := fn.Signature()
	recv := sig.Recv().Type()
	if types.IsInterface(selection.Recv()) {
		recv = selection.Recv()
	}
	arg, ok := watchedMethod(recv, fn.Name(), sig)
	if selection.Kind() == types.MethodExpr {
		arg.index++ // The receiver is an explicit argument in T.Method(x, ...).
	}
	return arg, ok
}
