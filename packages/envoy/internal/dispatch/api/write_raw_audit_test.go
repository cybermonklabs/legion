//go:build !race

package api

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

const rawAuditPGX = "github.com/jackc/pgx/v5"
const rawAuditStore = "github.com/sjawhar/envoy/internal/dispatch/store"

type rawUseKey struct {
	pkg, function, kind, target, role, class string
}

type rawUse struct {
	key               rawUseKey
	at                ast.Node
	receiver          ast.Expr
	direct, forbidden bool
	retryBoundary     string
	retryFunction     *ast.CallExpr
}

type rawUseReason struct {
	count              int
	reason, background string
}

func rawAuditName(t types.Type) string {
	if t == nil {
		return ""
	}
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil {
		return n.Obj().Pkg().Path() + "." + n.Obj().Name()
	}
	return ""
}

func rawAuditType(t types.Type) bool {
	switch rawAuditName(t) {
	case rawAuditPGX + "/pgxpool.Pool", rawAuditPGX + "/pgxpool.Conn", rawAuditPGX + "/pgxpool.Tx", rawAuditPGX + ".Conn", rawAuditPGX + "/pgconn.PgConn":
		return true
	}
	return false
}

func rawContains(t types.Type) bool {
	seen := map[types.Type]bool{}
	var visit func(types.Type) bool
	visit = func(t types.Type) bool {
		if t == nil || seen[t] {
			return false
		}
		seen[t] = true
		if rawAuditType(t) {
			return true
		}
		t = types.Unalias(t)
		if named, ok := t.(*types.Named); ok {
			switch rawAuditName(named) {
			case rawAuditStore + ".Pool", rawAuditStore + ".classedTx", rawAuditStore + ".savepoint":
				return false
			}
			for i := range named.TypeArgs().Len() {
				if visit(named.TypeArgs().At(i)) {
					return true
				}
			}
			t = named.Underlying()
		}
		switch t := t.(type) {
		case *types.Pointer:
			return visit(t.Elem())
		case *types.Slice:
			return visit(t.Elem())
		case *types.Array:
			return visit(t.Elem())
		case *types.Chan:
			return visit(t.Elem())
		case *types.Map:
			return visit(t.Key()) || visit(t.Elem())
		case *types.Struct:
			for field := range t.Fields() {
				if field.Embedded() && visit(field.Type()) {
					return true
				}
			}
		case *types.Tuple:
			for v := range t.Variables() {
				if visit(v.Type()) {
					return true
				}
			}
		case *types.Signature:
			return visit(t.Params()) || visit(t.Results())
		case *types.TypeParam:
			return visit(t.Constraint())
		case *types.Interface:
			for i := range t.NumEmbeddeds() {
				if visit(t.EmbeddedType(i)) {
					return true
				}
			}
		case *types.Union:
			for i := range t.Len() {
				if visit(t.Term(i).Type()) {
					return true
				}
			}
		}
		return false
	}
	return visit(t)
}

func rawAuditFunction(f *types.Func) string {
	if f == nil {
		return ""
	}
	return f.Origin().FullName()
}

func rawAuditRecorded(f *types.Func, sig *types.Signature) bool {
	return f != nil && f.Pkg() != nil && f.Pkg().Path() == rawAuditStore && f.Signature().Recv() == nil && f.Name() == "BeginOn" &&
		sig != nil && sig.Params().Len() == 3 && rawAuditName(sig.Params().At(1).Type()) == rawAuditPGX+"/pgxpool.Conn" &&
		sig.Results().Len() == 2 && rawAuditName(sig.Results().At(0).Type()) == rawAuditPGX+".Tx" && types.Identical(sig.Results().At(1).Type(), types.Universe.Lookup("error").Type())
}

func rawAuditedPackage(path string) bool {
	return (strings.HasPrefix(path, "github.com/sjawhar/envoy/internal/dispatch/") || path == "github.com/sjawhar/envoy/cmd/dispatch") &&
		path != rawAuditStore && path != rawAuditStore+"/advisorystore"
}

func rawAcquires(t types.Type) bool {
	if t == nil || rawAuditName(t) == rawAuditPGX+".Tx" {
		return false
	}
	methods := types.NewMethodSet(t)
	for i := range methods.Len() {
		sig, ok := methods.At(i).Type().(*types.Signature)
		if !ok {
			continue
		}
		for result := range sig.Results().Variables() {
			if rawContains(result.Type()) {
				return true
			}
		}
		for param := range sig.Params().Variables() {
			if fn, ok := param.Type().Underlying().(*types.Signature); ok && rawContains(fn) {
				return true
			}
		}
	}
	return false
}

func rawFactoryHandoff(from, to types.Type) bool {
	return from != nil && to != nil && !types.IsInterface(from) && types.IsInterface(to) && rawAcquires(to)
}

func rawMethodKind(receiver, name string) string {
	switch receiver {
	case rawAuditPGX + "/pgxpool.Pool":
		switch name {
		case "Close", "Acquire", "AcquireAllIdle", "AcquireFunc", "Reset", "Ping", "Stat", "Config":
			return "lifecycle"
		case "Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginTx":
			return "send"
		}
	case rawAuditPGX + "/pgxpool.Conn":
		switch name {
		case "Release", "Ping":
			return "lifecycle"
		case "Conn", "Hijack", "PgConn":
			return "handle"
		case "Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginTx":
			return "send"
		}
	case rawAuditPGX + "/pgxpool.Tx":
		switch name {
		case "Conn", "LargeObjects":
			return "handle"
		case "Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "Prepare", "Commit", "Rollback":
			return "send"
		}
	case rawAuditPGX + ".Conn":
		switch name {
		case "Close", "Ping", "Config", "TypeMap", "IsClosed", "Deallocate", "DeallocateAll", "WaitForNotification":
			return "lifecycle"
		case "PgConn":
			return "handle"
		case "Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Begin", "BeginTx", "Prepare", "LoadType", "LoadTypes":
			return "send"
		}
	case rawAuditPGX + "/pgconn.PgConn":
		switch name {
		case "Close", "Ping", "PID", "TxStatus", "IsClosed", "IsBusy", "ParameterStatus", "WaitForNotification", "CleanupDone", "EscapeString", "CheckConn", "SyncConn", "CustomData", "CancelRequest", "Deallocate", "ReceiveMessage":
			return "lifecycle"
		case "Conn", "Hijack", "Frontend", "StartPipeline":
			return "handle"
		case "Exec", "ExecParams", "ExecPrepared", "ExecStatement", "Prepare", "CopyTo", "CopyFrom", "ExecBatch":
			return "send"
		}
	}
	return "unknown"
}

type rawAudit struct {
	path                string
	file                *ast.File
	info                *types.Info
	classify            func(ast.Expr) string
	parents             []ast.Node
	uses                []rawUse
	readable            func(*types.Func) bool
	contains, factories map[types.Type]bool
}

func (a *rawAudit) hasRaw(t types.Type) bool {
	if result, found := a.contains[t]; found {
		return result
	}
	result := rawContains(t)
	a.contains[t] = result
	return result
}

func (a *rawAudit) acquires(t types.Type) bool {
	if result, found := a.factories[t]; found {
		return result
	}
	result := t != nil && !types.IsInterface(t) && rawAcquires(t)
	a.factories[t] = result
	return result
}

func (a *rawAudit) hidesRaw(t types.Type) bool {
	return t != nil && (a.hasRaw(t) || types.IsInterface(t) && rawAcquires(t))
}

func (a *rawAudit) object(e ast.Expr) types.Object {
	switch e := ast.Unparen(e).(type) {
	case *ast.IndexExpr:
		return a.object(e.X)
	case *ast.IndexListExpr:
		return a.object(e.X)
	case *ast.Ident:
		return a.info.ObjectOf(e)
	case *ast.SelectorExpr:
		if sel := a.info.Selections[e]; sel != nil {
			return sel.Obj()
		}
		return a.info.Uses[e.Sel]
	}
	return nil
}

func (a *rawAudit) identity(e ast.Expr) string {
	if e == nil {
		return "unresolved"
	}
	if index, ok := ast.Unparen(e).(*ast.IndexExpr); ok {
		return a.identity(index.X) + "[" + types.ExprString(index.Index) + "]"
	}
	if selector, ok := ast.Unparen(e).(*ast.SelectorExpr); ok {
		if sel := a.info.Selections[selector]; sel != nil {
			return types.TypeString(sel.Recv(), nil) + "." + sel.Obj().Name() + " on " + a.identity(selector.X)
		}
	}
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		return a.identity(call.Fun) + " " + types.ExprString(call)
	}
	if obj := a.object(e); obj != nil {
		if f, ok := obj.(*types.Func); ok {
			return rawAuditFunction(f)
		}
		if v, ok := obj.(*types.Var); ok && v.IsField() {
			for i := len(a.parents) - 1; i >= 0; i-- {
				if literal, ok := a.parents[i].(*ast.CompositeLit); ok {
					return types.TypeString(a.info.TypeOf(literal), nil) + "." + v.Name()
				}
			}
		}
		return obj.String()
	}
	return types.ExprString(e)
}

func (a *rawAudit) owner() string {
	for i := len(a.parents) - 1; i >= 0; i-- {
		if fn, ok := a.parents[i].(*ast.FuncDecl); ok {
			if f, ok := a.info.Defs[fn.Name].(*types.Func); ok {
				if f.Name() == "init" {
					ordinal := 0
					for _, declaration := range a.file.Decls {
						if candidate, ok := declaration.(*ast.FuncDecl); ok && candidate.Name.Name == "init" {
							ordinal++
						}
						if declaration == fn {
							break
						}
					}
					return rawAuditFunction(f) + " " + strconv.Itoa(ordinal)
				}
				return rawAuditFunction(f)
			}
		}
	}
	for i := 0; i < len(a.parents); i++ {
		if spec, ok := a.parents[i].(*ast.ValueSpec); ok && len(spec.Names) > 0 {
			ordinal := 0
			for _, declaration := range a.file.Decls {
				group, ok := declaration.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, item := range group.Specs {
					candidate, ok := item.(*ast.ValueSpec)
					if ok && candidate.Pos() < spec.Pos() && len(candidate.Names) > 0 && candidate.Names[0].Name == spec.Names[0].Name {
						ordinal++
					}
				}
			}
			return "initializer " + spec.Names[0].Name + " " + strconv.Itoa(ordinal+1)
		}
		if spec, ok := a.parents[i].(*ast.TypeSpec); ok {
			return "type " + spec.Name.Name
		}
	}
	return "package " + a.file.Name.Name
}

func (a *rawAudit) functionReference(expr ast.Expr) {
	if id, ok := expr.(*ast.Ident); ok && a.info.Defs[id] != nil {
		return
	}
	f, ok := a.object(expr).(*types.Func)
	callbackBegin := f != nil && f.Pkg() != nil && f.Pkg().Path() == rawAuditPGX && (f.Name() == "BeginFunc" || f.Name() == "BeginTxFunc")
	if !ok || !callbackBegin && !a.hasRaw(a.info.TypeOf(expr)) {
		return
	}
	if _, selected := expr.(*ast.Ident); selected {
		if len(a.parents) > 1 {
			if _, ok := a.parents[len(a.parents)-2].(*ast.SelectorExpr); ok {
				return
			}
		}
	}
	var child ast.Node = expr
	for i := len(a.parents) - 2; i >= 0; i-- {
		switch parent := a.parents[i].(type) {
		case *ast.ParenExpr:
			child = parent
			continue
		case *ast.IndexExpr:
			if parent.X == child {
				child = parent
				continue
			}
		case *ast.IndexListExpr:
			if parent.X == child {
				child = parent
				continue
			}
		case *ast.CallExpr:
			if parent.Fun == child {
				return
			}
		}
		break
	}
	if callbackBegin {
		a.emit(expr, "send", rawAuditFunction(f), "bound callback begin", "begin", true, false, nil)
		return
	}
	if f.Signature().Recv() == nil {
		a.emit(expr, "function", rawAuditFunction(f), "bound function", "", false, false, nil)
	}
}

func (a *rawAudit) emit(at ast.Node, kind, target, role, class string, direct, forbidden bool, receiver ast.Expr) {
	a.uses = append(a.uses, rawUse{key: rawUseKey{a.path, a.owner(), kind, target, role, class}, at: at, direct: direct, forbidden: forbidden, receiver: receiver})
}

func (a *rawAudit) method(selector *ast.SelectorExpr) {
	selection := a.info.Selections[selector]
	if selection == nil || selection.Kind() == types.FieldVal {
		return
	}
	f, ok := selection.Obj().(*types.Func)
	if !ok || f.Signature().Recv() == nil || !rawAuditType(f.Signature().Recv().Type()) {
		return
	}
	kind := rawMethodKind(rawAuditName(f.Signature().Recv().Type()), f.Name())
	if kind == "lifecycle" {
		return
	}
	var call *ast.CallExpr
	for i := len(a.parents) - 2; i >= 0; i-- {
		if _, ok := a.parents[i].(*ast.ParenExpr); ok {
			continue
		}
		call, _ = a.parents[i].(*ast.CallExpr)
		if call != nil && ast.Unparen(call.Fun) != selector {
			call = nil
		}
		break
	}
	receiver := selector.X
	if selection.Kind() == types.MethodExpr && call != nil && len(call.Args) > 0 {
		receiver = call.Args[0]
	}
	class := ""
	if kind == "send" {
		class = "unknown"
		switch f.Name() {
		case "Begin", "BeginTx":
			class = "begin"
		case "CopyFrom":
			class = "Copy"
		}
		if call != nil {
			offset := 0
			if selection.Kind() == types.MethodExpr {
				offset = 1
			}
			for i, param := range slices.Collect(f.Signature().Params().Variables()) {
				if param.Name() == "sql" && i+offset < len(call.Args) {
					if rawSQLRewriter(a.info, call.Args[i+offset+1:]) {
						class = "unknown"
					} else {
						class = a.classify(call.Args[i+offset])
					}
				}
			}
			if class == "Read" || class == "Lock" {
				return
			}
		}
	}
	directHandle := kind == "handle" && !rawContains(a.info.TypeOf(selector))
	if directHandle {
		class = "unknown"
	}
	at := ast.Node(selector)
	if call != nil {
		at = call
	}
	role := "receiver " + a.identity(receiver)
	if call == nil {
		role = "bound " + role
	}
	a.emit(at, kind, rawAuditFunction(f), role, class, kind == "send" || directHandle, kind == "unknown", receiver)
}

func (a *rawAudit) into(value ast.Expr, from, to types.Type, target, role string, local bool) {
	if !a.hasRaw(from) {
		if !rawFactoryHandoff(from, to) {
			return
		}
	}
	if local && to != nil && types.Identical(from, to) {
		return
	}
	a.emit(value, "transfer", target, role, "", false, false, nil)
	if role == "element" || role == "map key" || role == "map value" || role == "channel" || role == "address" {
		a.uses[len(a.uses)-1].retryBoundary = "raw handle enters opaque container or pointer storage"
	}
}

func (a *rawAudit) assignment(value ast.Expr, lhs []ast.Expr, rhs []ast.Expr) {
	for i, right := range rhs {
		if ast.Unparen(right) != value {
			continue
		}
		if len(lhs) == len(rhs) {
			a.destination(value, a.info.TypeOf(value), lhs[i], "assignment "+strconv.Itoa(i))
			return
		}
		if len(rhs) == 1 {
			if tuple, ok := a.info.TypeOf(value).(*types.Tuple); ok {
				for j := range min(tuple.Len(), len(lhs)) {
					a.destination(value, tuple.At(j).Type(), lhs[j], "tuple assignment "+strconv.Itoa(j))
				}
				return
			}
		}
	}
	a.emit(value, "unknown", types.ExprString(value), "assignment", "", false, true, nil)
}

func (a *rawAudit) destination(value ast.Expr, from types.Type, left ast.Expr, role string) {
	if id, ok := left.(*ast.Ident); ok && id.Name == "_" {
		return
	}
	v, _ := a.object(left).(*types.Var)
	_, identifier := ast.Unparen(left).(*ast.Ident)
	local := identifier && v != nil && !v.IsField() && v.Kind() != types.PackageVar
	before := len(a.uses)
	a.into(value, from, a.info.TypeOf(left), a.identity(left), role, local)
	switch ast.Unparen(left).(type) {
	case *ast.StarExpr, *ast.IndexExpr:
		for i := before; i < len(a.uses); i++ {
			a.uses[i].retryBoundary = "raw handle stored through a pointer or container element"
		}
	}
}

func (a *rawAudit) argument(value ast.Expr, call *ast.CallExpr, index int) {
	if tv := a.info.Types[call.Fun]; tv.IsType() {
		a.into(value, a.info.TypeOf(value), tv.Type, types.TypeString(tv.Type, nil), "conversion", false)
		return
	}
	if builtin, ok := a.object(call.Fun).(*types.Builtin); ok {
		switch builtin.Name() {
		case "len", "cap", "clear", "close", "new", "make":
			return
		case "append":
			to := a.info.TypeOf(call.Args[0])
			if to != nil && index > 0 && !call.Ellipsis.IsValid() {
				if slice, ok := to.Underlying().(*types.Slice); ok {
					to = slice.Elem()
				}
			}
			a.into(value, a.info.TypeOf(value), to, builtin.Name(), "argument "+strconv.Itoa(index), false)
			if a.hasRaw(a.info.TypeOf(value)) {
				a.uses[len(a.uses)-1].retryBoundary = "raw handle appended to a slice"
			}
			return
		case "copy", "delete":
			if a.hasRaw(a.info.TypeOf(value)) {
				a.emit(value, "transfer", builtin.Name(), "argument "+strconv.Itoa(index), "", false, false, nil)
			}
			return
		default:
			a.emit(value, "unknown", builtin.Name(), "argument "+strconv.Itoa(index), "", false, true, nil)
			return
		}
	}
	f, _ := a.object(call.Fun).(*types.Func)
	funType := a.info.TypeOf(call.Fun)
	if funType == nil {
		a.emit(value, "unknown", a.identity(call.Fun), "argument", "", false, true, nil)
		return
	}
	sig, _ := funType.Underlying().(*types.Signature)
	if sig == nil {
		a.emit(value, "unknown", a.identity(call.Fun), "argument", "", false, true, nil)
		return
	}
	if rawAuditRecorded(f, sig) {
		return
	}
	var from []types.Type
	if tuple, ok := a.info.TypeOf(value).(*types.Tuple); ok && len(call.Args) == 1 {
		for t := range tuple.Variables() {
			from = append(from, t.Type())
		}
	} else {
		from = []types.Type{a.info.TypeOf(value)}
	}
	for part, typ := range from {
		argument := index + part
		if f != nil && f.Pkg() != nil && f.Pkg().Path() == rawAuditPGX &&
			(f.Name() == "BeginFunc" || f.Name() == "BeginTxFunc") && argument == 1 && a.hasRaw(typ) {
			a.emit(call, "send", rawAuditFunction(f), "receiver "+a.identity(value), "begin", true, false, value)
			continue
		}
		var to types.Type
		if sig.Variadic() && argument >= sig.Params().Len()-1 {
			to = sig.Params().At(sig.Params().Len() - 1).Type()
			if !call.Ellipsis.IsValid() {
				if slice, ok := to.(*types.Slice); ok {
					to = slice.Elem()
				}
			}
		} else if argument < sig.Params().Len() {
			to = sig.Params().At(argument).Type()
		}
		if argument == 0 {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if selection := a.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr &&
					types.IsInterface(selection.Recv()) && a.hasRaw(typ) {
					method, _, _ := types.LookupFieldOrMethod(typ, false, nil, selection.Obj().Name())
					concrete, ok := method.(*types.Func)
					if !ok {
						a.emit(call, "unknown", a.identity(call.Fun), "receiver "+a.identity(value), "", false, true, value)
						continue
					}
					kind := rawMethodKind(rawAuditName(typ), concrete.Name())
					if kind == "lifecycle" {
						continue
					}
					class := ""
					if kind == "send" {
						class = "unknown"
						switch concrete.Name() {
						case "Begin", "BeginTx":
							class = "begin"
						case "CopyFrom":
							class = "Copy"
						}
						for i, param := range slices.Collect(concrete.Signature().Params().Variables()) {
							if param.Name() == "sql" && i+1 < len(call.Args) {
								if rawSQLRewriter(a.info, call.Args[i+2:]) {
									class = "unknown"
								} else {
									class = a.classify(call.Args[i+1])
								}
							}
						}
						if class == "Read" || class == "Lock" {
							continue
						}
					}
					directHandle := kind == "handle" && !rawContains(concrete.Signature())
					if directHandle {
						class = "unknown"
					}
					a.emit(call, kind, rawAuditFunction(concrete), "receiver "+a.identity(value), class, kind == "send" || directHandle, kind == "unknown", value)
					continue
				}
				if selection := a.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr && rawAuditType(selection.Recv()) {
					continue
				}
			}
		}
		originIndex := argument
		if selection, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if selected := a.info.Selections[selection]; selected != nil && selected.Kind() == types.MethodExpr {
				originIndex--
			}
		}
		originCarries := f != nil && originIndex >= 0 && originIndex < f.Origin().Signature().Params().Len() &&
			a.hasRaw(f.Origin().Signature().Params().At(originIndex).Type())
		local := originCarries && a.readable != nil && a.readable(f.Origin()) && (f.Signature().Recv() == nil || !types.IsInterface(f.Signature().Recv().Type()))
		before := len(a.uses)
		if sig.Variadic() && argument >= sig.Params().Len()-1 {
			local = false
		}
		a.into(value, typ, to, a.identity(call.Fun), "argument "+strconv.Itoa(argument), local)
		for i := before; i < len(a.uses); i++ {
			switch {
			case sig.Variadic() && argument >= sig.Params().Len()-1:
				a.uses[i].retryBoundary = "raw handle passed as a variadic argument"
			case f == nil && to != nil && types.IsInterface(to):
				a.uses[i].retryBoundary = "raw handle passed as an interface to an unresolved function value"
				a.uses[i].retryFunction = call
			}
		}
	}
}

func (a *rawAudit) composite(value ast.Expr, literal *ast.CompositeLit, keyed *ast.KeyValueExpr) {
	typ := a.info.TypeOf(literal)
	if typ == nil {
		a.emit(value, "unknown", types.ExprString(literal), "literal", "", false, true, nil)
		return
	}
	if ptr, ok := typ.(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	var to types.Type
	role := "element"
	target := types.TypeString(typ, nil)
	switch t := typ.Underlying().(type) {
	case *types.Struct:
		var field *types.Var
		if keyed != nil {
			field, _ = a.object(keyed.Key).(*types.Var)
		} else {
			for i, element := range literal.Elts {
				if element == value && i < t.NumFields() {
					field = t.Field(i)
				}
			}
		}
		if field != nil {
			to = field.Type()
			role = "field " + field.Name()
		}
	case *types.Slice:
		to = t.Elem()
	case *types.Array:
		to = t.Elem()
	case *types.Map:
		if keyed != nil && keyed.Key == value {
			to = t.Key()
			role = "map key"
		} else {
			to = t.Elem()
			role = "map value"
		}
	default:
		a.emit(value, "unknown", target, "literal", "", false, true, nil)
		return
	}
	a.into(value, a.info.TypeOf(value), to, target, role, false)
}

func (a *rawAudit) returned(value ast.Expr, ret *ast.ReturnStmt) {
	var sig *types.Signature
	named := false
	for i := len(a.parents) - 2; i >= 0 && sig == nil; i-- {
		switch fn := a.parents[i].(type) {
		case *ast.FuncDecl:
			if f, ok := a.info.Defs[fn.Name].(*types.Func); ok {
				sig = f.Signature()
				named = true
			}
		case *ast.FuncLit:
			sig, _ = a.info.TypeOf(fn.Type).(*types.Signature)
		}
	}
	if sig != nil {
		for i, result := range ret.Results {
			if ast.Unparen(result) != value {
				continue
			}
			if tuple, ok := a.info.TypeOf(value).(*types.Tuple); ok && len(ret.Results) == 1 {
				for j := range min(tuple.Len(), sig.Results().Len()) {
					a.into(value, tuple.At(j).Type(), sig.Results().At(j).Type(), a.owner(), "result "+strconv.Itoa(j), named)
				}
				return
			}
			if i < sig.Results().Len() {
				a.into(value, a.info.TypeOf(value), sig.Results().At(i).Type(), a.owner(), "result "+strconv.Itoa(i), named)
				return
			}
		}
	}
	a.emit(value, "unknown", a.owner(), "return", "", false, true, nil)
}

func (a *rawAudit) placed(value ast.Expr) {
	tv := a.info.Types[value]
	relevant := a.hasRaw(tv.Type) || a.acquires(tv.Type)
	if tuple, ok := tv.Type.(*types.Tuple); ok {
		for item := range tuple.Variables() {
			relevant = relevant || a.acquires(item.Type())
		}
	}
	if !tv.IsValue() || !relevant {
		return
	}
	if id, ok := value.(*ast.Ident); ok && a.info.Defs[id] != nil {
		return
	}
	if _, ok := value.(*ast.ParenExpr); ok {
		return
	}
	var child ast.Node = value
	for i := len(a.parents) - 2; i >= 0; i-- {
		switch parent := a.parents[i].(type) {
		case *ast.ParenExpr:
			child = parent
			continue
		case *ast.SelectorExpr:
			if parent.X == child {
				return
			}
			if parent.Sel == child {
				return
			}
		case *ast.CallExpr:
			if parent.Fun == child {
				return
			}
			for index, arg := range parent.Args {
				if arg == child {
					a.argument(value, parent, index)
					return
				}
			}
		case *ast.AssignStmt:
			for _, left := range parent.Lhs {
				if left == child {
					return
				}
			}
			a.assignment(value, parent.Lhs, parent.Rhs)
			return
		case *ast.ValueSpec:
			var lhs []ast.Expr
			for _, name := range parent.Names {
				lhs = append(lhs, name)
			}
			a.assignment(value, lhs, parent.Values)
			return
		case *ast.KeyValueExpr:
			if i > 0 {
				if literal, ok := a.parents[i-1].(*ast.CompositeLit); ok {
					a.composite(value, literal, parent)
					return
				}
			}
		case *ast.CompositeLit:
			a.composite(value, parent, nil)
			return
		case *ast.ReturnStmt:
			a.returned(value, parent)
			return
		case *ast.IndexExpr:
			if parent.X == child {
				return
			}
			if parent.Index == child {
				if typ := a.info.TypeOf(parent.X); typ != nil {
					if mapping, ok := typ.Underlying().(*types.Map); ok {
						a.into(value, tv.Type, mapping.Key(), a.identity(parent.X), "map key", false)
						return
					}
				}
				if a.hasRaw(tv.Type) {
					a.emit(value, "unknown", a.identity(parent.X), "map key", "", false, true, nil)
					a.uses[len(a.uses)-1].retryBoundary = "raw handle enters opaque map-key storage"
				}
				return
			}
		case *ast.SliceExpr:
			if parent.X == child {
				return
			}
		case *ast.StarExpr:
			return
		case *ast.UnaryExpr:
			if parent.Op == token.AND {
				if a.hasRaw(tv.Type) {
					a.emit(value, "transfer", a.identity(value), "address", "", false, false, nil)
					a.uses[len(a.uses)-1].retryBoundary = "raw handle address enters pointer storage"
				}
				return
			}
			if parent.Op == token.ARROW {
				return
			}
		case *ast.BinaryExpr:
			if (parent.Op == token.EQL || parent.Op == token.NEQ) && (a.info.Types[parent.X].IsNil() || a.info.Types[parent.Y].IsNil()) {
				return
			}
		case *ast.SendStmt:
			if typ := a.info.TypeOf(parent.Chan); typ != nil {
				if channel, ok := typ.Underlying().(*types.Chan); ok {
					a.into(value, tv.Type, channel.Elem(), a.identity(parent.Chan), "channel", false)
					return
				}
			}
			if a.hasRaw(tv.Type) {
				a.emit(value, "unknown", a.identity(parent.Chan), "channel", "", false, true, nil)
				a.uses[len(a.uses)-1].retryBoundary = "raw handle enters opaque channel storage"
			}
			return
		case *ast.RangeStmt:
			return
		case *ast.TypeAssertExpr:
			return
		case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
			return
		}
		if a.hasRaw(tv.Type) {
			a.emit(value, "unknown", types.ExprString(value), fmt.Sprintf("parent %T", a.parents[i]), "", false, true, nil)
		}
		return
	}
	if a.hasRaw(tv.Type) {
		a.emit(value, "unknown", types.ExprString(value), "no parent", "", false, true, nil)
	}
}

func auditRawFile(path string, file *ast.File, info *types.Info, classify func(ast.Expr) string, readable func(*types.Func) bool) []rawUse {
	a := rawAudit{path: path, file: file, info: info, classify: classify, readable: readable, contains: map[types.Type]bool{}, factories: map[types.Type]bool{}}
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			a.parents = a.parents[:len(a.parents)-1]
			return true
		}
		a.parents = append(a.parents, n)
		switch n := n.(type) {
		case *ast.StructType:
			for _, field := range n.Fields.List {
				if len(field.Names) == 0 && rawAuditType(info.TypeOf(field.Type)) {
					a.emit(field, "embedded", types.TypeString(info.TypeOf(field.Type), nil), "field", "", false, true, nil)
				}
			}
		case *ast.SelectorExpr:
			a.method(n)
			a.functionReference(n)
		case *ast.Ident:
			a.functionReference(n)
			if instance, ok := info.Instances[n]; ok {
				for i := range instance.TypeArgs.Len() {
					if a.hasRaw(instance.TypeArgs.At(i)) {
						a.emit(n, "generic", a.identity(n), "type argument "+strconv.Itoa(i)+" "+types.TypeString(instance.TypeArgs.At(i), nil), "", false, false, nil)
					}
				}
			}
		case *ast.TypeAssertExpr:
			if n.Type != nil && a.hidesRaw(info.TypeOf(n.Type)) {
				a.emit(n, "assertion", types.TypeString(info.TypeOf(n.Type), nil), "result", "", false, false, nil)
			}
		case *ast.CaseClause:
			for _, typ := range n.List {
				if a.hidesRaw(info.TypeOf(typ)) {
					a.emit(typ, "assertion", types.TypeString(info.TypeOf(typ), nil), "type switch", "", false, false, nil)
				}
			}
		case *ast.RangeStmt:
			typ := info.TypeOf(n.X)
			if typ == nil {
				break
			}
			if ptr, ok := typ.Underlying().(*types.Pointer); ok {
				typ = ptr.Elem()
			}
			var key, value types.Type
			switch typ := typ.Underlying().(type) {
			case *types.Map:
				key, value = typ.Key(), typ.Elem()
			case *types.Slice:
				value = typ.Elem()
			case *types.Array:
				value = typ.Elem()
			case *types.Chan:
				key = typ.Elem()
			case *types.Signature:
				if typ.Params().Len() == 1 {
					if yield, ok := typ.Params().At(0).Type().Underlying().(*types.Signature); ok {
						if yield.Params().Len() > 0 {
							key = yield.Params().At(0).Type()
						}
						if yield.Params().Len() > 1 {
							value = yield.Params().At(1).Type()
						}
					}
				}
			default:
				if a.hasRaw(info.TypeOf(n.X)) {
					a.emit(n, "unknown", types.ExprString(n.X), "range source", "", false, true, nil)
				}
			}
			if n.Key != nil {
				a.destination(n.Key, key, n.Key, "range key")
			}
			if n.Value != nil {
				a.destination(n.Value, value, n.Value, "range value")
			}
		}
		if expression, ok := n.(ast.Expr); ok {
			a.placed(expression)
		}
		return true
	})
	return a.uses
}

type rawReasonFailure struct {
	key rawUseKey
	why string
}

func rawReasonFailures(uses []rawUse, reasons map[rawUseKey]rawUseReason) []rawReasonFailure {
	counts := map[rawUseKey]int{}
	var failures []rawReasonFailure
	for _, use := range uses {
		counts[use.key]++
		if use.forbidden {
			failures = append(failures, rawReasonFailure{use.key, "unrecognized raw use: " + rawUseLabel(use.key) + " syntax " + fmt.Sprintf("%T", use.at)})
		}
	}
	for key, count := range counts {
		reason, ok := reasons[key]
		if !ok || strings.TrimSpace(reason.reason) == "" || reason.count != count {
			failures = append(failures, rawReasonFailure{key, fmt.Sprintf("%s: got %d uses, reason count %d, present=%t", rawUseLabel(key), count, reason.count, ok)})
		}
	}
	for key := range reasons {
		if counts[key] == 0 {
			failures = append(failures, rawReasonFailure{key, "stale raw-use reason: " + rawUseLabel(key)})
		}
	}
	return failures
}

func matchRawReasons(uses []rawUse, reasons map[rawUseKey]rawUseReason) []string {
	var failures []string
	for _, failure := range rawReasonFailures(uses, reasons) {
		failures = append(failures, failure.why)
	}
	return failures
}

func rawUseLabel(key rawUseKey) string {
	return strings.Join([]string{key.pkg, key.function, key.kind, key.target, key.role, key.class}, "\t")
}
