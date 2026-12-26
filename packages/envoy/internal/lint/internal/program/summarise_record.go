package program

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/types/objectpath"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

func (b *builder) record() {
	for _, n := range b.nodes {
		if n.recorded {
			n.index = len(b.pkg.Functions)
			b.pkg.Functions = append(b.pkg.Functions, Function{})
		}
	}
	kept := map[*node][]*call{}
	for _, n := range b.nodes {
		if n.recorded {
			walkPaths(n)
			kept[n] = b.indexCalls(n)
		}
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		fn := n.function
		fn.Name, fn.Receiver, fn.At, fn.Ordinal = n.name, n.receiver, b.pos(n.at), n.ordinal
		if n.lit != nil {
			fn.Code, fn.Names = LiteralCode(b.pass.Fset, n.lit), NamedDeclarations(b.pass.TypesInfo, n.lit.Body, n.sig)
			holder := n.declaring
			if holder != nil {
				sink := b.collectionSink(holder.body, holder.sig, b.collectionFunctionRef(holder.object), b.collectionEffect)
				fn.PinSent = sink.LiteralPinSent(n.lit)
			} else {
				holder = n
				for holder.within != nil {
					holder = holder.within
				}
				sink := b.collectionSink(&ast.BlockStmt{Lbrace: holder.lit.Pos(), List: []ast.Stmt{&ast.ExprStmt{X: holder.lit}}, Rbrace: holder.lit.End()}, nil, Ref{}, b.collectionEffect)
				fn.PinSent = sink.LiteralPinSent(n.lit)
			}
		}
		if n.declaring != nil {
			fn.Declaring = n.declaring.index + 1
		}
		if n.within != nil {
			fn.Within = n.within.index + 1
		}
		fn.Goes = n.goes
		if n.sig != nil {
			fn.Signed, fn.CarriesOut = true, CarriesOut(n.sig, b.pass.Pkg)
			if n.sig.Variadic() {
				fn.Variadic = n.sig.Params().Len()
			}
		}
		fn.Census = b.recordLeaves(n, b.recordCensus(n))
		if n.unwraps != "" {
			fn.Unwraps = b.str(n.unwraps) + 1
		}
		owner, outer := b.keptOwner(n)
		n.keeping = ReadKeeping(b.pass.TypesInfo, n.body, n.sig, owner, outer)
		fn.Calls = b.recordCalls(n, kept[n])
		for _, each := range n.keeping.Rewrites {
			fn.Rewrites = append(fn.Rewrites, Rewrite{At: b.pos(each.At), How: each.How, Name: each.Name, Defer: each.Defer, Ordinal: each.Ordinal})
		}
		for _, each := range n.keeping.Derives {
			fn.Derives = append(fn.Derives, Selector{At: b.pos(each.At), Name: each.Name})
		}
		fn.Census, fn.Returns = b.recordStatus(n, fn.Census)
		for _, each := range n.funcReturns {
			fn.FuncReturns = append(fn.FuncReturns, Returned{Result: each.Result, From: b.reads(n, each.From)})
		}
		fn.RowStatements = b.recordRowStatements(n)
		for _, variable := range n.assigns {
			fn.Assigns = append(fn.Assigns, b.str(objectName(variable)))
		}
		for index := range fn.Interfaces {
			fn.Interfaces[index].Method = b.str(n.interfaceMethods[index])
		}
		fn.Assigned = slices.Sorted(maps.Keys(n.assigned))
		fn.Carries = slices.Sorted(maps.Keys(n.carries))
		fn.Uses = recordUses(n.uses)
		if n.lit != nil && n.within != nil && n.within.recorded {
			fn.Value = recordValue(b.valueUses(n.within, n.lit, 0))
		}
		fn.Results = b.recordResults(n)
		fn.Outside = b.recordOutside(n)
		b.pkg.Functions[n.index] = fn
	}
	b.recordUnkept()
	b.recordTypes()
	b.recordStores()
	b.recordConversions()
	b.recordConverted()
	b.recordSentinels()
	b.recordContexts()
	b.recordRows()
	b.recordCollectionEffects()
	b.recordCollectionCallbackEffects()
	b.recordCollectionReceiverFields()
	b.recordTexts()
	b.recordCollectionCallbackObligations()
	b.recordAssignedVars()
	b.recordFieldsAndMaps()
	b.recordTextInitializations()
	b.recordCalledExported()
	for _, file := range b.sources {
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && report.InModule(path) {
				b.pkg.Imports = append(b.pkg.Imports, Import{Path: path, At: b.pos(spec.Pos())})
			}
		}
	}
	b.recordCodes()
	if b.pass.Pkg.Path() == docsPackage {
		if lock, ok := b.pass.Pkg.Scope().Lookup(copyLockConstant).(*types.Const); ok && b.inSource(lock.Pos()) &&
			lock.Val().Kind() == constant.String {
			b.pkg.CopyLock = sqltext.Collapse(constant.StringVal(lock.Val()))
			b.pkg.CopyLockAt = b.pos(lock.Pos())
		}
	}
}

func (b *builder) recordRowStatements(n *node) []RowStatement {
	if n.sink == nil {
		return nil
	}
	var statements []RowStatement
	for _, each := range n.sink.RowStatements() {
		statements = append(statements, RowStatement{Hash: b.str(each.Hash), Insert: b.str(each.Insert), OneRow: each.OneRow})
	}
	return statements
}

func (b *builder) indexCalls(n *node) []*call {
	var kept []*call
	for _, c := range n.calls {
		c.index = -1
		if c.live {
			kept = append(kept, c)
		}
	}
	slices.SortStableFunc(kept, func(x, y *call) int {
		switch {
		case x.first >= 0 && y.first >= 0:
			return x.first - y.first
		case x.first >= 0:
			return -1
		case y.first >= 0:
			return 1
		}
		return 0
	})
	for index, c := range kept {
		c.index = index
	}
	return kept
}

func (b *builder) recordCalls(n *node, kept []*call) []Call {
	byFirst := map[int]int{}
	for index, c := range kept {
		if c.first >= 0 {
			byFirst[c.first] = index
		}
	}
	calls := make([]Call, len(kept))
	for index, c := range kept {
		record := Call{At: b.pos(c.expr.Pos()), Flags: c.flags, Arity: len(c.expr.Args), Kept: b.kept(n.keeping.Calls[c.expr])}
		if len(c.expr.Args) == 1 {
			_, record.TupleArgs = b.pass.TypesInfo.TypeOf(c.expr.Args[0]).(*types.Tuple)
		}
		if c.ranges != nil {
			record.At, record.Arity = b.pos(c.ranges.Range), 1
			record.Funcs = append(record.Funcs, ArgFrom{Index: 0, From: []Read{{Kind: ReadInert, Name: b.str("")}}})
		}
		if c.first < 0 {
			record.Flags |= Unordered
		}
		record.Names, _ = b.value(c.names)
		if origin := ResultOrigin(b.pass.TypesInfo, n.body, c.expr); origin != nil {
			record.From, record.Reads = b.pos(origin.Pos()), true
		}
		if c.variable != nil {
			record.Var = b.str(b.varKey(c.variable)) + 1
		}
		if c.field != nil {
			record.Field = b.str(b.varKey(c.field.Origin())) + 1
		}
		if record.Names.Func == 0 && record.Names.Interface == 0 {
			record.Expr = types.ExprString(c.expr.Fun)
		}
		for at, passed := range c.passed {
			if b.targetLive(passed) {
				if value, ok := b.value(passed); ok {
					record.Passed = append(record.Passed, value)
					record.PassedAt = append(record.PassedAt, c.passedAt[at])
				}
			}
		}
		for at, handed := range c.handed {
			record.Handed = append(record.Handed, b.str(b.varKey(handed))+1)
			record.HandedAt = append(record.HandedAt, c.handedAt[at])
		}
		record.Hooks = b.hooksOf(c.expr)
		var before []int
		for first := range c.after.all() {
			if at, ok := byFirst[first]; ok {
				before = append(before, at)
			}
		}
		slices.Sort(before)
		record.After = runs(before)
		if b.readsArguments(c) {
			record.Flags |= ReadArgs
			for at, argument := range c.expr.Args {
				if !isString(b.pass.TypesInfo.TypeOf(argument)) {
					continue
				}
				text, known := b.fold.Text(argument)
				param := -1
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					param = index
				}
				texts, vars := b.constantTexts(n, argument)
				record.Args = append(record.Args, Arg{Index: at, Text: sqltext.Collapse(text), Known: known, Texts: texts, TextVars: vars, Param: param})
			}
		}
		if n.sink != nil {
			record.InertVariadic, record.ForwardsVariadic = n.sink.InertVariadic(c.expr)
		}
		for at, argument := range c.expr.Args {
			typ := b.staticType(argument)
			if pgxType(b.pass.TypesInfo.TypeOf(argument), "Row") && n.sink != nil {
				switch read, always, param, hash := n.sink.RowOrigin(argument); {
				case always:
					record.Rows = append(record.Rows, Held{Arg: at, Param: -2})
				case read:
					record.Rows = append(record.Rows, Held{Arg: at, Param: -1, Statement: b.str(hash)})
				case param >= 0:
					record.Rows = append(record.Rows, Held{Arg: at, Param: param})
				}
			}
			switch {
			case typ == nil:
			case runsInside(typ):
				record.Inside = append(record.Inside, at)
			case mayHoldPool(typ):
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					record.Holds = append(record.Holds, Held{Arg: at, Param: index})
				}
			}
		}
		if signature, ok := callSignature(b.pass.TypesInfo, c.expr); ok && n.sink != nil {
			params := signature.Params()
			inner := n.sink.Spread(c.expr)
			for at, argument := range c.expr.Args {
				if record.TupleArgs {
					continue
				}
				var param types.Type
				switch {
				case signature.Variadic() && at >= params.Len()-1 && c.expr.Ellipsis.IsValid():
					elem := params.At(params.Len() - 1).Type().(*types.Slice).Elem()
					if _, isFunc := elem.Underlying().(*types.Signature); isFunc {
						record.Funcs = append(record.Funcs, ArgFrom{Index: at, From: b.reads(n, n.sink.SpreadFuncs(argument))})
					}
				case signature.Variadic() && at >= params.Len()-1:
					param = params.At(params.Len() - 1).Type().(*types.Slice).Elem()
				case at < params.Len():
					param = params.At(at).Type()
				}
				if param == nil {
					continue
				}
				if types.Identical(param, errorType) && inner == nil {
					record.Errors = append(record.Errors, ArgFrom{Index: at, From: b.reads(n, n.sink.Origins(argument))})
				}
				if _, isFunc := param.Underlying().(*types.Signature); isFunc {
					record.Funcs = append(record.Funcs, ArgFrom{Index: at, From: b.reads(n, n.sink.FuncOrigins(argument))})
				}
			}
			if record.TupleArgs {
				for at := range params.Len() {
					typ := params.At(at).Type()
					if signature.Variadic() && at == params.Len()-1 {
						typ = typ.(*types.Slice).Elem()
					}
					if isFuncType(typ) {
						origin := Origin{Kind: ReadUnread, Name: "tuple arguments the summary cannot follow"}
						if inner != nil {
							fn := calledFunc(b.pass.TypesInfo, inner)
							if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context" && at < fn.Signature().Results().Len() &&
								isFuncType(fn.Signature().Results().At(at).Type()) {
								from := n.sink.result(inner, at, readsFunc, map[*types.Var]bool{})
								if from.Kind == ReadOutside && from.Call == inner && from.Result == at {
									origin = from
								}
							}
						}
						record.Funcs = append(record.Funcs, ArgFrom{Index: at, From: b.reads(n, []Origin{origin})})
					}
				}
			}
			if inner != nil {
				for at := range params.Len() {
					if types.Identical(params.At(at).Type(), errorType) {
						record.Errors = append(record.Errors, ArgFrom{Index: at, From: b.reads(n, n.sink.ResultOrigins(inner, at))})
					}
				}
			}
			if receiver := FuncReceiver(b.pass.TypesInfo, c.expr); receiver != nil {
				record.Funcs = append(record.Funcs, ArgFrom{Index: -1, From: b.reads(n, n.sink.FuncOrigins(receiver))})
			}
			if b.calledFunction(c.expr) == nil {
				if ContextFunc(b.pass.TypesInfo.TypeOf(c.expr.Fun)) {
					record.Flags |= ThroughContext
				}
				record.Through = b.reads(n, n.sink.FuncOrigins(c.expr.Fun))
				record.Arguments = b.reads(n, n.sink.passed(c.expr, map[*types.Var]bool{}))
			}
		}
		calls[index] = record
	}
	return calls
}

func (b *builder) readsArguments(c *call) bool {
	return c.variable != nil || b.moduleInterface(c.names) || len(b.carried(c.names)) > 0 ||
		slices.ContainsFunc(c.passed, func(t target) bool { return len(b.carried(t)) > 0 })
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func runs(indices []int) []int {
	var out []int
	for _, index := range indices {
		if len(out) > 0 && out[len(out)-1] == index {
			out[len(out)-1]++
			continue
		}
		out = append(out, index, index+1)
	}
	return out
}

func (b *builder) value(t target) (Value, bool) {
	switch {
	case t.node != nil && t.node.recorded:
		return Value{Func: t.node.index + 1}, true
	case t.node != nil && t.node.object != nil:
		return Value{Func: -(b.ref(Ref{Path: b.pkg.Path, Name: t.node.name}) + 1)}, true
	case t.fn != nil && t.fn.Pkg() != nil:
		return Value{Func: -(b.ref(Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}) + 1)}, true
	case t.iface != nil:
		return b.interfaceMethod(t.iface, t.within), true
	}
	return Value{}, false
}

func (b *builder) ref(ref Ref) int {
	if index, ok := b.refs[ref]; ok {
		return index
	}
	b.refs[ref] = len(b.pkg.Refs)
	b.pkg.Refs = append(b.pkg.Refs, ref)
	return b.refs[ref]
}

func (b *builder) str(s string) int {
	if index, ok := b.strs[s]; ok {
		return index
	}
	b.strs[s] = len(b.pkg.Strings)
	b.pkg.Strings = append(b.pkg.Strings, s)
	return b.strs[s]
}

func (b *builder) pos(p token.Pos) Pos {
	file := b.pass.Fset.File(p)
	if file == nil {
		return Pos{File: -1}
	}
	index, seen := b.places[file]
	if !seen {
		index = -1
		if site, ok := report.SiteOf(b.pass, p); ok {
			if known, ok := b.files[site.Path]; ok {
				index = known
			} else {
				index = len(b.pkg.Files)
				b.files[site.Path] = index
				b.pkg.Files = append(b.pkg.Files, site.Path)
			}
		}
		b.places[file] = index
	}
	if index < 0 {
		return Pos{File: -1}
	}
	position := file.PositionFor(p, false)
	return Pos{File: index, Line: position.Line, Column: position.Column}
}

func (b *builder) inSource(p token.Pos) bool {
	file := b.pass.Fset.File(p)
	return file != nil && strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go")
}

func (b *builder) hooksOf(c *ast.CallExpr) []CallHook {
	fn := calledFunc(b.pass.TypesInfo, c)
	if fn == nil || len(hookErrors[fn.FullName()]) == 0 {
		return nil
	}
	recv := fn.Signature().Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	structure, _ := recv.Underlying().(*types.Struct)
	var records []CallHook
	for _, hook := range hookErrors[fn.FullName()] {
		record := CallHook{Result: hook.Result, Unread: true}
		switch {
		case hook.Field != "" && structure != nil:
			for index := range structure.NumFields() {
				if field := structure.Field(index); field.Name() == hook.Field {
					record.Var, record.Unread = b.str(b.varKey(field.Origin()))+1, false
				}
			}
		case hook.Interface != "":
			if named, ok := fn.Pkg().Scope().Lookup(hook.Interface).(*types.TypeName); ok {
				if selection := types.NewMethodSet(named.Type()).Lookup(fn.Pkg(), hook.Method); selection != nil {
					if method, ok := selection.Obj().(*types.Func); ok {
						record.Names, record.Unread = b.interfaceMethod(method, nil), false
					}
				}
			}
		}
		records = append(records, record)
	}
	return records
}

func (b *builder) interfaceMethod(fn *types.Func, within *types.Named) Value {
	index := b.interfaceIndex(fn.Signature().Recv().Type(), within)
	method := slices.IndexFunc(b.pkg.Interfaces[index].Methods, func(m Method) bool { return m.ID == fn.Id() })
	return Value{Interface: index + 1, Method: method}
}

func (b *builder) interfaceIndex(recv types.Type, within *types.Named) int {
	key := types.TypeString(recv, nil)
	set := recv.Underlying()
	withinKey := ""
	if within != nil {
		withinKey, set = types.TypeString(within, nil), within.Underlying()
	}
	index, ok := b.ifaces[key+"\x00"+withinKey]
	if !ok {
		iface := Interface{Key: key, Within: withinKey}
		if named, isNamed := recv.(*types.Named); isNamed {
			iface.Name = named.Obj().Name()
			if named.Obj().Pkg() != nil {
				iface.Name = named.Obj().Pkg().Name() + "." + iface.Name
			}
		}
		if underlying, isInterface := set.(*types.Interface); isInterface {
			for i := range underlying.NumMethods() {
				method := underlying.Method(i)
				iface.Methods = append(iface.Methods, Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))})
			}
		}
		index = len(b.pkg.Interfaces)
		b.ifaces[key+"\x00"+withinKey] = index
		b.pkg.Interfaces = append(b.pkg.Interfaces, iface)
	}
	return index
}

func (b *builder) argumentType(argument ast.Expr, elements bool) (name, iface int, typed bool) {
	t := b.pass.TypesInfo.TypeOf(argument)
	if slice, ok := t.Underlying().(*types.Slice); ok && elements {
		t = slice.Elem()
	}
	switch {
	case types.IsInterface(t):
		return b.str(types.TypeString(t, nil)), b.interfaceIndex(t, nil) + 1, true
	case ModuleMethods(t):
		return b.str(moduleTypeKey(t)), 0, true
	}
	return 0, 0, false
}

func signature(sig *types.Signature) string {
	var text strings.Builder
	tuple := func(vars *types.Tuple, variadic bool) {
		for i := range vars.Len() {
			if i > 0 {
				text.WriteString(", ")
			}
			t := vars.At(i).Type()
			if variadic && i == vars.Len()-1 {
				if slice, ok := t.(*types.Slice); ok {
					text.WriteString("...")
					t = slice.Elem()
				}
			}
			text.WriteString(types.TypeString(t, nil))
		}
	}
	text.WriteString("func(")
	tuple(sig.Params(), sig.Variadic())
	text.WriteString(")")
	if sig.Results().Len() > 0 {
		text.WriteString(" (")
		tuple(sig.Results(), false)
		text.WriteString(")")
	}
	return text.String()
}

func (b *builder) varKey(v *types.Var) string {
	if v.Pkg() == nil {
		return v.Name()
	}
	if key := b.keyer.Key(v); key != "" {
		return key
	}
	path := v.Pkg().Path()
	if p := b.pos(v.Pos()); p.File >= 0 && v.Pkg() == b.pass.Pkg {
		return fmt.Sprintf("%s@%s:%d:%d.%s", path, b.pkg.Files[p.File], p.Line, p.Column, v.Name())
	}
	return path + "@" + v.Name()
}

// Keyer names a variable or a struct field the same way in every pass that can name it (Key).
type Keyer struct {
	encoder *objectpath.Encoder
	fields  map[*types.Package]map[*types.Var]string
}

// NewKeyer is a Keyer with nothing read yet.
func NewKeyer() *Keyer {
	return &Keyer{encoder: new(objectpath.Encoder), fields: map[*types.Package]map[*types.Var]string{}}
}

// Key is v's key: a package-level variable by its package's path and its name, a field of a
// package-level named type (or of a package-level variable of a struct type) by that name and the
// fields that lead to it, and any other through objectpath; "" where none names it.
func (k *Keyer) Key(v *types.Var) string {
	if v.Pkg() == nil {
		return ""
	}
	path := v.Pkg().Path()
	if v.Parent() == v.Pkg().Scope() {
		return path + "." + v.Name()
	}
	if v.IsField() {
		if name, ok := k.fieldNames(v.Pkg())[v]; ok {
			return path + "." + name
		}
	}
	if encoded, err := k.encoder.For(v); err == nil {
		return path + "#" + string(encoded)
	}
	return ""
}

func (k *Keyer) fieldNames(pkg *types.Package) map[*types.Var]string {
	if names, ok := k.fields[pkg]; ok {
		return names
	}
	names := map[*types.Var]string{}
	var walk func(t types.Type, prefix string)
	walk = func(t types.Type, prefix string) {
		structure, ok := t.(*types.Struct)
		if !ok {
			return
		}
		for field := range structure.Fields() {
			name := prefix + "." + field.Name()
			if _, held := names[field]; !held {
				names[field] = name
			}
			walk(field.Type(), name)
		}
	}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		switch object := scope.Lookup(name).(type) {
		case *types.TypeName:
			if named, ok := object.Type().(*types.Named); ok && !object.IsAlias() {
				walk(named.Underlying(), name)
			}
		case *types.Var:
			walk(object.Type(), name)
		}
	}
	k.fields[pkg] = names
	return names
}
