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

// The summary's record of each function the builder keeps (record): its calls in the path walk's
// order, the values, references, strings and positions they are written with, the interfaces they
// name, and the keys of variables and struct fields, the same in every pass that can name them
// (Keyer).

// record writes the summary of every function it keeps, the method sets, the stores, the
// imports and the copy lock.
func (b *builder) record() {
	for _, n := range b.nodes {
		if n.recorded {
			n.index = len(b.pkg.Functions)
			b.pkg.Functions = append(b.pkg.Functions, Function{})
		}
	}
	// Every kept call is indexed before any read is written, since a read of a function's local
	// can name the call of a literal it holds (reads).
	kept := map[*node][]*call{}
	for _, n := range b.nodes {
		if n.recorded {
			// The path walk's order is read only by the calls the summary keeps.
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
			fn.Code = LiteralCode(b.pass.Fset, n.lit)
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
	b.recordTexts()
	b.recordAssignedVars()
	b.recordFieldsAndMaps()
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

// recordRowStatements is function.RowStatements: each statement of n's QueryRows that a stop can
// pin (Sink.RowStatements).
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

// indexCalls gives each call of n that can run something a rule reads its place in the path
// walk's order, the calls it does not read after them, and -1 to every other call; it answers the
// calls it keeps in that order.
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

// recordCalls writes each call of n indexCalls keeps, in its order.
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
				record.Through = b.reads(n, n.sink.FuncOrigins(c.expr.Fun))
				record.Arguments = b.reads(n, n.sink.passed(c.expr, map[*types.Var]bool{}))
			}
		}
		calls[index] = record
	}
	return calls
}

// readsArguments is whether c's string arguments may be the SQL of a statement it runs: a call of
// a function that carries one of its arguments (Function.Carries), or that is passed such a
// function, which a rule may take it to run with those arguments; a call of a method of an
// interface of the module (whose implementations a root resolves); or a call through a variable
// or field.
func (b *builder) readsArguments(c *call) bool {
	return c.variable != nil || b.moduleInterface(c.names) || len(b.carried(c.names)) > 0 ||
		slices.ContainsFunc(c.passed, func(t target) bool { return len(b.carried(t)) > 0 })
}

// isString is whether t is a string type.
func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// runs writes sorted, distinct indices as runs [from, to).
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

// value writes t as a Value: a body the summary keeps by its place in Functions, any other
// function by a Ref, an interface method by its interface and its place there. ok is false for a
// literal the summary does not keep.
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

// ref is the index of ref in Refs, added once.
func (b *builder) ref(ref Ref) int {
	if index, ok := b.refs[ref]; ok {
		return index
	}
	b.refs[ref] = len(b.pkg.Refs)
	b.pkg.Refs = append(b.pkg.Refs, ref)
	return b.refs[ref]
}

// str is the index of s in Strings, added once.
func (b *builder) str(s string) int {
	if index, ok := b.strs[s]; ok {
		return index
	}
	b.strs[s] = len(b.pkg.Strings)
	b.pkg.Strings = append(b.pkg.Strings, s)
	return b.strs[s]
}

// pos names p, a position in one of the package's non-test files. A file's place in Files is read
// once, through report.SiteOf, and every other position in it from its line table.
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

// inSource is whether p is in one of the package's non-test files.
func (b *builder) inSource(p token.Pos) bool {
	file := b.pass.Fset.File(p)
	return file != nil && strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go")
}

// hooksOf is each hook of c, a call of a method hookErrors names, as the call records it
// (Call.Hooks), in hookErrors' order: the key of the field of the receiver's struct that holds
// it, or the method of the interface of the method's own package; Unread where the receiver's
// type has no such field or the package no such method. None for any other call.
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

// interfaceMethod writes the interface method fn as a Value, adding its interface to Interfaces
// once for each interface within, an embedding one the call's operand has, nil for none.
func (b *builder) interfaceMethod(fn *types.Func, within *types.Named) Value {
	index := b.interfaceIndex(fn.Signature().Recv().Type(), within)
	method := slices.IndexFunc(b.pkg.Interfaces[index].Methods, func(m Method) bool { return m.ID == fn.Id() })
	return Value{Interface: index + 1, Method: method}
}

// interfaceIndex is the place in Interfaces of the interface recv, read within within (nil for
// none), added once.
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

// argumentType writes the type of argument, a ReadArgument's (elements, a spread slice's
// elements), as a Read keeps it: Strings[name] the type, "<path>.<name>" for a named type of the
// module, and for an interface iface, the index + 1 in Interfaces of that interface. typed is
// false for an argument of a func type, which a Read keeps as the func value it is.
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

// signature is a method's signature without its receiver and its parameters' names, as
// types.Identical compares two.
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

// varKey names a variable or a struct field the same way in every pass that can name it
// (Keyer.Key); and a variable no other package can name (a local, a field of a local type) by its
// package and its place.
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

// fieldNames names each field of pkg's package-level named struct types, and of its package-level
// variables of a struct type, by the name of the type or variable and the fields that lead to it
// through struct types that are no named types.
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
