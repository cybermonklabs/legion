package sqlsites

import (
	"go/ast"
	"go/types"
	"maps"

	"golang.org/x/tools/go/types/typeutil"
)

const (
	pgxPath    = "github.com/jackc/pgx/v5"
	poolPath   = pgxPath + "/pgxpool"
	pgconnPath = pgxPath + "/pgconn"
	storePath  = "github.com/sjawhar/envoy/internal/dispatch/store"
)

type typeName struct{ pkg, name string }

// ArgumentKind identifies the input consumed by a SQL execution.
type ArgumentKind uint8

const (
	StatementArgument ArgumentKind = iota
	IdentifierArgument
	BatchArgument
	// IncludedBatchArgument is a raw batch that joins a typed one, whose Send is the execution.
	IncludedBatchArgument
	PreparedNameArgument
	PreparedStatementArgument
	ReceiverStatementArgument
	ReceiverBatchArgument
	TypedStatementArgument
)

// ExecutionArgument identifies an execution's SQL input.
type ExecutionArgument struct {
	Kind  ArgumentKind
	Index int
}

var runners = map[string]ExecutionArgument{
	"Exec": {StatementArgument, 1}, "Query": {StatementArgument, 1}, "QueryRow": {StatementArgument, 1},
	"SendBatch": {BatchArgument, 1}, "CopyFrom": {IdentifierArgument, 1},
}

var poolEntries = map[string]ExecutionArgument{
	"ExecStatement": {TypedStatementArgument, 1}, "QueryStatement": {TypedStatementArgument, 1},
	"QueryRowStatement": {TypedStatementArgument, 1}, "ExecLockWaitStatement": {TypedStatementArgument, 1},
}

var storePoolCalls = func() map[string]ExecutionArgument {
	calls := maps.Clone(runners)
	maps.Copy(calls, poolEntries)
	return calls
}()

var watchedTypes = map[typeName]map[string]ExecutionArgument{
	{storePath, "Statement"}: {
		"Exec":               {ReceiverStatementArgument, 0},
		"Query":              {ReceiverStatementArgument, 0},
		"QueryRow":           {ReceiverStatementArgument, 0},
		"QueueWrite":         {ReceiverStatementArgument, 0},
		"ExecLockWait":       {ReceiverStatementArgument, 0},
		"ExecLockWaitTag":    {ReceiverStatementArgument, 0},
		"QueueLockWait":      {ReceiverStatementArgument, 0},
		"QueueWriteLockWait": {ReceiverStatementArgument, 0},
	},
	{storePath, "Batch"}: {
		"Queue":   {TypedStatementArgument, 0},
		"Include": {IncludedBatchArgument, 0},
		"Send":    {ReceiverBatchArgument, 0},
	},
	{storePath, "Pool"}:       storePoolCalls,
	{storePath, "WriteBatch"}: {"Queue": {StatementArgument, 1}, "QueueBuilt": {StatementArgument, 1}, "QueueLockWait": {StatementArgument, 1}},
	{pgxPath, "Tx"}:           {"Prepare": {StatementArgument, 2}},
	{pgxPath, "Conn"}:         {"Prepare": {StatementArgument, 2}},
	{pgxPath, "Batch"}:        {"Queue": {StatementArgument, 0}},
	{poolPath, "Pool"}:        runners,
	{poolPath, "Conn"}:        runners,
	{pgconnPath, "Batch"}: {
		"ExecParams":    {StatementArgument, 0},
		"ExecPrepared":  {PreparedNameArgument, 0},
		"ExecStatement": {PreparedStatementArgument, 0},
	},
	{pgconnPath, "PgConn"}: {
		"Exec":          {StatementArgument, 1},
		"ExecParams":    {StatementArgument, 1},
		"Prepare":       {StatementArgument, 2},
		"CopyFrom":      {StatementArgument, 2},
		"CopyTo":        {StatementArgument, 2},
		"ExecBatch":     {BatchArgument, 1},
		"ExecPrepared":  {PreparedNameArgument, 1},
		"ExecStatement": {PreparedStatementArgument, 1},
	},
	{pgconnPath, "Pipeline"}: {
		"SendQueryParams":    {StatementArgument, 0},
		"SendPrepare":        {StatementArgument, 1},
		"SendQueryPrepared":  {PreparedNameArgument, 0},
		"SendQueryStatement": {PreparedStatementArgument, 0},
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

// Execution requires compiler-resolved function identity, not a method name alone.
// Interface receivers retain their selected identity; concrete promoted methods use
// their declaring receiver. Callers account for method-expression or SSA receiver offsets.
func Execution(fn *types.Func, recv types.Type) (ExecutionArgument, bool) {
	if fn == nil {
		return ExecutionArgument{}, false
	}
	sig := fn.Signature()
	if sig.Recv() == nil {
		return ExecutionArgument{StatementArgument, 2}, fn.Pkg() != nil && fn.Pkg().Path() == storePath && (fn.Name() == "QueueExec" || fn.Name() == "QueueLockWait")
	}
	if recv == nil || !types.IsInterface(recv) {
		recv = sig.Recv().Type()
	}
	name := fn.Name()
	id := qualifiedType(recv)
	if arg, ok := watchedTypes[id][name]; ok {
		return arg, true
	}
	if id == (typeName{pgxPath, "Conn"}) || id == (typeName{pgxPath, "Tx"}) {
		arg, ok := runners[name]
		return arg, ok
	}
	if !types.IsInterface(recv) || !sig.Variadic() || sig.Params().Len() != 3 {
		return ExecutionArgument{}, false
	}
	param := sig.Params()
	entry, typed := poolEntries[name]
	switch {
	case typed && qualifiedType(param.At(1).Type()) == (typeName{storePath, "Statement"}):
	case (name == "Exec" || name == "Query" || name == "QueryRow") && types.Identical(param.At(1).Type(), types.Typ[types.String]):
		entry = runners[name]
	default:
		return ExecutionArgument{}, false
	}
	_, contextNamed := types.Unalias(param.At(0).Type()).(*types.Named)
	args, slice := types.Unalias(param.At(2).Type()).(*types.Slice)
	if contextNamed && qualifiedType(param.At(0).Type()) == (typeName{"context", "Context"}) &&
		slice && types.Identical(args.Elem(), types.Universe.Lookup("any").Type()) {
		return entry, true
	}
	return ExecutionArgument{}, false
}

func watchedCall(info *types.Info, call *ast.CallExpr) (ExecutionArgument, bool) {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[sel]; selection != nil {
			return watchedSelection(selection)
		}
	}
	fn, _ := typeutil.Callee(info, call).(*types.Func)
	return Execution(fn, nil)
}

func watchedSelection(selection *types.Selection) (ExecutionArgument, bool) {
	if selection == nil || selection.Kind() == types.FieldVal {
		return ExecutionArgument{}, false
	}
	fn := selection.Obj().(*types.Func)
	arg, ok := Execution(fn, selection.Recv())
	if selection.Kind() == types.MethodExpr && arg.Kind != ReceiverStatementArgument && arg.Kind != ReceiverBatchArgument {
		arg.Index++
	}
	return arg, ok
}
