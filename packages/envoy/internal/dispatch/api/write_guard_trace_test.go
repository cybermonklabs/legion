//go:build !race

package api

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// exemptStore reports whether path is the store package, whose classed types hold raw values by
// design and which the one-way-in check leaves to them. Its sub-packages are server code like any
// other.
func exemptStore(path string) bool { return path == guardStore }

// paramsJudgedAtCallers are the parameters of a raw type of each declared function that the
// module's code only calls directly, never taking it as a value (through an interface or a type
// parameter included), and that implements no method of an interface of another module that the
// module's code names, which that module may call: the trace sees every argument of such a
// parameter. A function literal, or a function taken as a value, can receive a raw value from code
// the trace does not read, so its parameter stays where its value is first held.
func (s *writeGuardGraph) paramsJudgedAtCallers() map[*types.Var]bool {
	called := map[*ast.Ident]bool{}
	for _, calls := range s.calls {
		for _, call := range calls {
			switch fun := guardUnwrap(call.Fun).(type) {
			case *ast.Ident:
				called[fun] = true
			case *ast.SelectorExpr:
				called[fun.Sel] = true
			}
		}
	}
	valued := map[*types.Func]bool{}
	for id, obj := range s.info.Uses {
		f, ok := obj.(*types.Func)
		if !ok || called[id] {
			continue
		}
		valued[f.Origin()] = true
		// A method value taken through an interface or a type parameter runs whichever method of
		// the module the value holds.
		if recv := f.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
			for _, body := range s.funcTargets(f) {
				valued[body.object] = true
			}
		}
	}
	var outside []*types.Interface
	found := map[*types.Named]bool{}
	for _, value := range s.info.Types {
		named, ok := types.Unalias(value.Type).(*types.Named)
		if !ok || found[named] || named.Obj().Pkg() == nil || strings.HasPrefix(named.Obj().Pkg().Path(), guardModule) {
			continue
		}
		found[named] = true
		if iface, ok := named.Underlying().(*types.Interface); ok {
			outside = append(outside, iface)
		}
	}
	judged := map[*types.Var]bool{}
	for _, fn := range s.functions {
		if fn.object == nil || valued[fn.object] {
			continue
		}
		var raw []*types.Var
		for param := range fn.sig.Params().Variables() {
			if rawType(param.Type()) {
				raw = append(raw, param)
			}
		}
		if recv := fn.sig.Recv(); len(raw) > 0 && recv != nil {
			holder := recv.Type()
			if _, pointer := holder.(*types.Pointer); !pointer {
				holder = types.NewPointer(holder)
			}
			if slices.ContainsFunc(outside, func(iface *types.Interface) bool {
				method, _, _ := types.LookupFieldOrMethod(iface, false, fn.object.Pkg(), fn.object.Name())
				return method != nil && types.Implements(holder, iface)
			}) {
				continue
			}
		}
		for _, param := range raw {
			complete := true
			for _, call := range s.callers[fn] {
				if !slices.ContainsFunc(s.incoming[param], func(arg guardArgument) bool { return arg.expr == call }) {
					complete = false
					break
				}
			}
			judged[param] = complete
		}
	}
	return judged
}

// guardSpan is where a function's declaration lies, from its func keyword to the end of its body,
// and the index in spans of the innermost function whose declaration holds it, -1 for none.
type guardSpan struct {
	start, end token.Pos
	fn         *lockFunction
	parent     int
}

// spansOf is each function's guardSpan in the order the declarations start.
func spansOf(g *lockGraph) []guardSpan {
	starts := map[*ast.BlockStmt]token.Pos{}
	for _, source := range g.sources {
		for _, decl := range source.file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				starts[fn.Body] = fn.Pos()
			}
		}
	}
	for lit := range g.literals {
		starts[lit.Body] = lit.Pos()
	}
	spans := make([]guardSpan, 0, len(g.functions))
	for _, fn := range g.functions {
		spans = append(spans, guardSpan{start: starts[fn.body], end: fn.body.End(), fn: fn})
	}
	slices.SortFunc(spans, func(a, b guardSpan) int { return cmp.Compare(a.start, b.start) })
	var open []int
	for i := range spans {
		for len(open) > 0 && spans[open[len(open)-1]].end <= spans[i].start {
			open = open[:len(open)-1]
		}
		spans[i].parent = -1
		if len(open) > 0 {
			spans[i].parent = open[len(open)-1]
		}
		open = append(open, i)
	}
	return spans
}

// enclosingAt is the innermost function whose declaration holds pos, its parameters included; nil
// where pos is in none.
func (s *writeGuardGraph) enclosingAt(pos token.Pos) *lockFunction {
	i, _ := slices.BinarySearchFunc(s.spans, pos, func(span guardSpan, pos token.Pos) int {
		if span.start <= pos {
			return -1
		}
		return 1
	})
	for i--; i >= 0; i = s.spans[i].parent {
		if pos < s.spans[i].end {
			return s.spans[i].fn
		}
	}
	return nil
}

// guardFile is where a source file lies, and its package's import path.
type guardFile struct {
	start, end token.Pos
	path       string
}

// filesOf is each source's guardFile in the order the files start.
func filesOf(sources []moduleSource) []guardFile {
	files := make([]guardFile, 0, len(sources))
	for _, source := range sources {
		files = append(files, guardFile{source.file.FileStart, source.file.FileEnd, source.importPath})
	}
	slices.SortFunc(files, func(a, b guardFile) int { return cmp.Compare(a.start, b.start) })
	return files
}

// packageAt is the import path of the package whose source holds pos, "" for none.
func (s *writeGuardGraph) packageAt(pos token.Pos) string {
	i, _ := slices.BinarySearchFunc(s.files, pos, func(file guardFile, pos token.Pos) int {
		if file.start <= pos {
			return -1
		}
		return 1
	})
	if i--; i >= 0 && pos <= s.files[i].end {
		return s.files[i].path
	}
	return ""
}

// guardResult is result index of call.
type guardResult struct {
	call  *ast.CallExpr
	index int
}

// guardBegin is a begin whose transaction a callback's parameter is, and the receiver it began on.
type guardBegin struct {
	call     *ast.CallExpr
	receiver ast.Expr
}

func (s *writeGuardGraph) walkRawBindings(tuple func(moduleSource, *types.Var, guardResult), begin func(*lockFunction, *ast.CallExpr, *lockFunction, ast.Expr)) {
	bind := func(source moduleSource, lhs, rhs []ast.Expr) {
		if len(lhs) == len(rhs) || len(rhs) != 1 {
			return
		}
		call, ok := ast.Unparen(rhs[0]).(*ast.CallExpr)
		if !ok {
			return
		}
		for i, target := range lhs {
			if v := s.variable(target); v != nil {
				tuple(source, v, guardResult{call, i})
			}
		}
	}
	for _, source := range s.sources {
		if s.testPackages[source.importPath] || exemptStore(source.importPath) {
			continue
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				bind(source, n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				if len(n.Names) != len(n.Values) {
					names := make([]ast.Expr, len(n.Names))
					for i, name := range n.Names {
						names[i] = name
					}
					bind(source, names, n.Values)
				}
			}
			return true
		})
	}
	for _, fn := range s.functions {
		if s.testPackages[fn.path] || exemptStore(fn.path) {
			continue
		}
		for _, call := range s.calls[fn] {
			for _, f := range s.symbols(call.Fun) {
				if receiver, _, callback := s.beginCall(call, f); callback {
					for _, body := range s.bodies(call.Args[len(call.Args)-1]) {
						begin(fn, call, body, receiver)
					}
				}
			}
		}
	}
}

// guardJudge is how rawOrigin judges the raw pgx values it finds. outside reports a place whose raw
// values it does not count, as code outside the server's or under an exception; nil for none.
// assignmentsOnly limits the trace to the values assigned or passed to a variable, so an interface
// holds a raw value only where a value of a raw type reaches it so, and a call makes one only by
// its result's type.
type guardJudge struct {
	outside         func(token.Pos) bool
	assignmentsOnly bool
}

// guardTrace is one search of rawOrigin under its judge: what it found at each variable (held),
// call result (results) and method walk (walks) it has read, the origin it counts or whether only
// raw values the judge does not count reach there, and nothing at one it is still reading.
type guardTrace struct {
	guardJudge
	held    map[*types.Var]guardFlow
	results map[guardResult]guardFlow
	walks   map[guardMethodWalk]guardFlow
}

func (j guardJudge) trace() *guardTrace {
	return &guardTrace{j, map[*types.Var]guardFlow{}, map[guardResult]guardFlow{}, map[guardMethodWalk]guardFlow{}}
}

// made is the origin of a raw value made at n: n, or, where the judge does not count what is made
// there, none and covered.
func (t *guardTrace) made(n ast.Node) (origin ast.Node, covered bool) {
	if t.outside != nil && t.outside(n.Pos()) {
		return nil, true
	}
	return n, false
}

// madeFrom is the origin of a raw value made at n from the one the trace found as from and
// covered, as a begin makes a transaction of a pool: made(n) where it counts that one, else what
// it found of it.
func (t *guardTrace) madeFrom(n, from ast.Node, covered bool) (ast.Node, bool) {
	if from == nil {
		return nil, covered
	}
	return t.made(n)
}

// guardFlow gathers what a trace finds reaching one place: the origin it counts, and whether it
// found raw values it does not count.
type guardFlow struct {
	origin  ast.Node
	covered bool
}

// add takes one finding and reports whether it is an origin, which ends the search.
func (f *guardFlow) add(origin ast.Node, covered bool) bool {
	f.origin, f.covered = origin, f.covered || covered
	return origin != nil
}

func isRawPoolType(typ string) bool {
	return typ != sharedPool && poolStatementReceivers[typ] || typ == guardStore+".RawPool"
}

// rawType reports whether t is a raw pgx value's type (isRawPoolType).
func rawType(t types.Type) bool { return isRawPoolType(guardType(t)) }

// rawOrigin is where the trace finds the raw pgx value expr holds made, or, for a value of a raw
// type it finds no maker of, where that value is first held; nil where it finds no raw value the
// judge counts, covered where it finds only raw values the judge does not count. An interface or a
// type parameter holds a raw value only where the trace finds one reaching it (heldFlow). A
// parameter whose every argument the trace sees (judgedAtCallers) makes no value: the trace judges
// the one each caller passes, so such a parameter only tests pass a value to holds none in the
// server. Any other parameter of a raw type, as a function literal's or one of a function taken as
// a value, is where its value is first held, even where each argument the trace sees is one the
// judge does not count, as code the trace cannot read may pass another; so is every one by
// assignment alone (guardJudge).
func (s *writeGuardGraph) rawOrigin(expr ast.Expr, t *guardTrace) (origin ast.Node, covered bool) {
	if expr == nil {
		return nil, false
	}
	expr = ast.Unparen(expr)
	typ := s.info.TypeOf(expr)
	if typ == nil {
		return nil, false
	}
	raw := rawType(typ)
	if !raw && !types.IsInterface(typ) {
		return nil, false
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		return s.rawResult(call, 0, t)
	}
	v := s.variable(expr)
	var flow guardFlow
	if v != nil {
		if flow = s.heldFlow(v, t); flow.origin != nil {
			return flow.origin, false
		}
	}
	switch {
	case raw && v != nil && v.Kind() == types.ParamVar && !s.judgedAtCallers[v]:
		return t.made(guardPos(v.Pos()))
	case !raw || flow.covered:
		return nil, flow.covered
	case v != nil && s.judgedAtCallers[v] && !t.assignmentsOnly:
		return nil, false
	case v != nil && !v.IsField():
		return t.made(guardPos(v.Pos()))
	}
	return t.made(expr)
}

// heldFlow is what the trace finds reaching v: the first raw value it counts among the values
// assigned to v, the arguments passed for it by a call that runs its function (passesTo), counting
// the result a sole argument's call gives it (as g's in f(g())), the results of the calls it was
// given in a tuple and the transactions of the begins whose callback parameter it is, else whether
// it finds raw values there it does not count. By assignment alone it reads no call's result.
func (s *writeGuardGraph) heldFlow(v *types.Var, t *guardTrace) (flow guardFlow) {
	if found, seen := t.held[v]; seen {
		return found
	}
	t.held[v] = guardFlow{}
	defer func() { t.held[v] = flow }()
	for _, value := range s.values[v] {
		if flow.add(s.rawOrigin(value, t)) {
			return flow
		}
	}
	if !t.assignmentsOnly {
		for _, result := range s.results[v] {
			if flow.add(s.rawResult(result.call, result.index, t)) {
				return flow
			}
		}
	}
	for _, arg := range s.incoming[v] {
		switch {
		case !t.assignmentsOnly && !s.passesTo(arg.expr, v):
		case arg.result == nil:
			if flow.add(s.rawOrigin(arg.value, t)) {
				return flow
			}
		case !t.assignmentsOnly:
			if flow.add(s.rawResult(arg.result.call, arg.result.index, t)) {
				return flow
			}
		}
	}
	if !t.assignmentsOnly {
		for _, begin := range s.begunOn[v] {
			from, covered := s.rawOrigin(begin.receiver, t)
			if flow.add(t.madeFrom(begin.call, from, covered)) {
				return flow
			}
		}
	}
	return flow
}

// rawResult is rawOrigin of result index of call: the call itself where that result's type is raw
// (none where it is a method of a receiver whose raw values the judge does not count), where it is
// the transaction of a begin on a raw value, or where the call is a method of an interface or type
// parameter whose receiver holds a value with a method of that name that returns a raw type there,
// which only a result whose type is a type parameter allows (methodMakesRaw); else what the bodies
// the call runs return.
func (s *writeGuardGraph) rawResult(call *ast.CallExpr, index int, t *guardTrace) (origin ast.Node, covered bool) {
	key := guardResult{call, index}
	if found, seen := t.results[key]; seen {
		return found.origin, found.covered
	}
	t.results[key] = guardFlow{}
	defer func() { t.results[key] = guardFlow{origin, covered} }()
	if rawType(guardResultType(s.info.TypeOf(call), index)) {
		if t.outside != nil {
			r := s.callReceiver(call)
			if from, covered := s.rawOrigin(r, t); from == nil && covered {
				return nil, true
			}
		}
		return t.made(call)
	}
	if t.assignmentsOnly {
		return nil, false
	}
	var flow guardFlow
	for _, f := range s.symbols(call.Fun) {
		if receiver, begin, callback := s.beginCall(call, f); begin && !callback && index == 0 {
			from, covered := s.rawOrigin(receiver, t)
			if flow.add(t.madeFrom(call, from, covered)) {
				return flow.origin, false
			}
		}
		if r := s.receiver(call.Fun); f.Signature().Recv() != nil && r != nil && types.IsInterface(s.info.TypeOf(r)) {
			from, covered := s.methodMakesRaw(r, f, index, t)
			if flow.add(t.madeFrom(call, from, covered)) {
				return flow.origin, false
			}
		}
	}
	for _, body := range s.direct(call) {
		if classedAdapter(body) {
			continue
		}
		for _, ret := range s.allReturns[body] {
			if len(ret.Results) == 1 {
				if inner, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok {
					if _, tuple := s.info.TypeOf(inner).(*types.Tuple); tuple {
						if flow.add(s.rawResult(inner, index, t)) {
							return flow.origin, false
						}
						continue
					}
				}
			}
			if index < len(ret.Results) && flow.add(s.rawOrigin(ret.Results[index], t)) {
				return flow.origin, false
			}
		}
	}
	return nil, flow.covered
}

// guardMethodWalk marks a receiver variable methodMakesRaw has read for one method's result.
type guardMethodWalk struct {
	v     *types.Var
	name  string
	index int
}

// methodMakesRaw is where the trace finds a value for receiver r that has a method of f's name
// whose result index has a raw type, as rawOrigin is, and whether it finds such values only where
// its judge does not count them.
func (s *writeGuardGraph) methodMakesRaw(r ast.Expr, f *types.Func, index int, t *guardTrace) (origin ast.Node, covered bool) {
	r = ast.Unparen(r)
	typ := s.info.TypeOf(r)
	if typ == nil {
		return nil, false
	}
	if !types.IsInterface(typ) {
		method, _, _ := types.LookupFieldOrMethod(typ, true, f.Pkg(), f.Name())
		m, ok := method.(*types.Func)
		if !ok || !rawType(guardResultType(m.Signature().Results(), index)) {
			return nil, false
		}
		if rawType(typ) {
			return s.rawOrigin(r, t)
		}
		return t.made(r)
	}
	v := s.variable(r)
	if v == nil {
		return nil, false
	}
	key := guardMethodWalk{v, f.Name(), index}
	if found, seen := t.walks[key]; seen {
		return found.origin, found.covered
	}
	t.walks[key] = guardFlow{}
	defer func() { t.walks[key] = guardFlow{origin, covered} }()
	var flow guardFlow
	for _, value := range s.values[v] {
		if flow.add(s.methodMakesRaw(value, f, index, t)) {
			return flow.origin, false
		}
	}
	for _, arg := range s.incoming[v] {
		if arg.value != nil && flow.add(s.methodMakesRaw(arg.value, f, index, t)) {
			return flow.origin, false
		}
	}
	return nil, flow.covered
}

func guardResultType(t types.Type, index int) types.Type {
	if tuple, ok := t.(*types.Tuple); ok {
		if index < tuple.Len() {
			return tuple.At(index).Type()
		}
		return nil
	}
	if index == 0 {
		return t
	}
	return nil
}

// classedAdapter reports whether fn is a method of the store's classed types, whose results are
// classed whatever their bodies hold.
func classedAdapter(fn *lockFunction) bool {
	if fn.sig == nil || fn.sig.Recv() == nil {
		return false
	}
	switch guardType(fn.sig.Recv().Type()) {
	case sharedPool, guardStore + ".classedTx", guardStore + ".savepoint":
		return true
	}
	return false
}

// guardPos is a position as a node, for a diagnostic at a variable's declaration.
type guardPos token.Pos

func (p guardPos) Pos() token.Pos { return token.Pos(p) }
func (p guardPos) End() token.Pos { return token.Pos(p) }

// rawEscapes reports each raw pgx value the trace counts in checked's server code (linked) outside
// the store package that leaves the trace (rawOrigin) into a place whose type is not raw: passed to
// a call whose body the trace does not follow, or stored into a map, slice or channel, a positional
// struct field, through a pointer, or converted. It judges a function a write handler reaches by
// handled and any other by served, as oneWayIn does, and reports each value where the trace finds
// it made.
func (s *writeGuardGraph) rawEscapes(checked []*lockFunction, reached map[*lockFunction]bool, judgeFor func(*lockFunction) guardJudge) []guardDiagnostic {
	holders := s.rawTypes()
	canHold := func(t types.Type) bool {
		iface, ok := t.Underlying().(*types.Interface)
		return ok && slices.ContainsFunc(holders, func(raw types.Type) bool { return types.Implements(raw, iface) })
	}
	type held struct {
		v       *types.Var
		handled bool
	}
	origins := map[held]ast.Node{}
	qualifier := func(p *types.Package) string { return p.Name() }
	var out []guardDiagnostic
	for _, fn := range checked {
		if !s.linked[fn.path] || exemptStore(fn.path) || s.testPackages[fn.path] {
			continue
		}
		judge := judgeFor(fn)
		originOf := func(e ast.Expr) ast.Node {
			key := held{s.variable(e), reached[fn]}
			if origin, ok := origins[key]; ok && key.v != nil {
				return origin
			}
			origin, _ := s.rawOrigin(e, judge.trace())
			if key.v != nil {
				origins[key] = origin
			}
			return origin
		}
		var stack []ast.Node
		ast.Inspect(fn.body, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if _, literal := n.(*ast.FuncLit); literal {
				return false
			}
			parents := stack
			stack = append(stack, n)
			e, ok := n.(ast.Expr)
			if !ok || len(parents) == 0 || !s.rawCandidate(e, parents[len(parents)-1]) {
				return true
			}
			t := s.info.TypeOf(e)
			if !rawType(t) && !(types.IsInterface(t) && canHold(t)) {
				return true
			}
			how, at := s.rawEscape(parents, e)
			if how == "" {
				return true
			}
			origin := originOf(e)
			if origin == nil {
				return true
			}
			source := s.enclosingAt(origin.Pos())
			if source == nil {
				source = fn
			}
			out = append(out, guardDiagnostic{source, origin, fmt.Sprintf("raw pgx value %s (%s) escapes the trace at %s: %s",
				types.ExprString(e), types.TypeString(t, qualifier), s.line(fn.source, at), how)})
			return true
		})
	}
	return out
}

// rawTypes are the raw pgx values' types, which an interface can hold a raw value through.
func (s *writeGuardGraph) rawTypes() []types.Type {
	var out []types.Type
	found := map[string]bool{}
	for _, obj := range s.info.Uses {
		name, ok := obj.(*types.TypeName)
		if !ok || name.Pkg() == nil {
			continue
		}
		path := name.Pkg().Path() + "." + name.Name()
		if found[path] {
			continue
		}
		switch {
		case path == guardPGX+".Tx":
			out = append(out, name.Type())
		case isRawPoolType(path):
			out = append(out, types.NewPointer(name.Type()))
		default:
			continue
		}
		found[path] = true
	}
	return out
}

// rawCandidate reports whether e, under parent, is a value rawEscapes follows: a variable or field
// read, or a call with one result.
func (s *writeGuardGraph) rawCandidate(e ast.Expr, parent ast.Node) bool {
	switch e := e.(type) {
	case *ast.Ident:
		if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == e {
			return false
		}
		_, variable := s.info.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		_, variable := s.object(e).(*types.Var)
		return variable
	case *ast.CallExpr:
		_, tuple := s.info.TypeOf(e).(*types.Tuple)
		return !tuple && !s.info.Types[e.Fun].IsType()
	}
	return false
}

// rawEscape says how the value e, under parents, leaves the trace, and where. It says "" for a
// selector on it (a call of its method or a read of its field; a method value, which does leave the
// trace, is among what oneWayIn does not see), an assignment the trace follows (bind), an argument
// it follows (incoming) or whose parameter has a raw type, a return (rawResult), and a comparison.
func (s *writeGuardGraph) rawEscape(parents []ast.Node, e ast.Expr) (string, ast.Node) {
	child := ast.Node(e)
	i := len(parents) - 1
	for ; i >= 0; i-- {
		if _, paren := parents[i].(*ast.ParenExpr); !paren {
			break
		}
		child = parents[i]
	}
	if i < 0 {
		return "", nil
	}
	switch p := parents[i].(type) {
	case *ast.CallExpr:
		for index, arg := range p.Args {
			if arg == child {
				return s.rawArgumentEscape(p, index)
			}
		}
	case *ast.AssignStmt:
		for index, rhs := range p.Rhs {
			if rhs != child || len(p.Lhs) != len(p.Rhs) {
				continue
			}
			switch lhs := ast.Unparen(p.Lhs[index]).(type) {
			case *ast.IndexExpr:
				if !rawType(s.info.TypeOf(lhs)) {
					return "stored into a map or slice element", lhs
				}
			case *ast.StarExpr:
				if !rawType(s.info.TypeOf(lhs)) {
					return "stored through a pointer", lhs
				}
			}
		}
	case *ast.KeyValueExpr:
		if p.Value == child && i > 0 {
			if lit, ok := parents[i-1].(*ast.CompositeLit); ok {
				if m, ok := s.info.TypeOf(lit).Underlying().(*types.Map); ok && !rawType(m.Elem()) {
					return "stored into a map literal", p
				}
			}
		}
	case *ast.CompositeLit:
		literal := s.info.TypeOf(p).Underlying()
		if pointer, ok := literal.(*types.Pointer); ok {
			literal = pointer.Elem().Underlying()
		}
		for index, element := range p.Elts {
			if element != child {
				continue
			}
			switch u := literal.(type) {
			case *types.Struct:
				if index < u.NumFields() && !rawType(u.Field(index).Type()) {
					return "stored into a positional struct field", p
				}
			case *types.Slice:
				if !rawType(u.Elem()) {
					return "stored into a slice literal", p
				}
			case *types.Array:
				if !rawType(u.Elem()) {
					return "stored into an array literal", p
				}
			}
		}
	case *ast.SendStmt:
		if ch, ok := s.info.TypeOf(p.Chan).Underlying().(*types.Chan); ok && p.Value == child && !rawType(ch.Elem()) {
			return "sent on a channel", p
		}
	case *ast.UnaryExpr:
		if p.Op == token.AND {
			return "its address taken", p
		}
	}
	return "", nil
}

// rawArgumentEscape says how a raw value passed as argument index of call leaves the trace.
func (s *writeGuardGraph) rawArgumentEscape(call *ast.CallExpr, index int) (string, ast.Node) {
	if conversion := s.info.Types[call.Fun]; conversion.IsType() {
		if rawType(conversion.Type) {
			return "", nil
		}
		return "converted to " + types.ExprString(call.Fun), call
	}
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if builtin, ok := s.info.Uses[id].(*types.Builtin); ok {
			if slice, ok := s.info.TypeOf(call).Underlying().(*types.Slice); ok && builtin.Name() == "append" && index > 0 && !rawType(slice.Elem()) {
				return "appended to a slice", call
			}
			return "", nil
		}
	}
	offset := s.argumentOffset(call)
	if index < offset {
		return "", nil
	}
	for _, f := range s.symbols(call.Fun) {
		if receiver, begin, _ := s.beginCall(call, f); begin && receiver == call.Args[index] {
			return "", nil
		}
	}
	if sig, ok := s.info.TypeOf(call.Fun).Underlying().(*types.Signature); ok {
		params := sig.Params()
		var param types.Type
		switch {
		case sig.Variadic() && index >= params.Len()-1 && !call.Ellipsis.IsValid():
			if slice, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				param = slice.Elem()
			}
		case index < params.Len():
			param = params.At(index).Type()
		}
		// A raw-typed parameter takes the value into code that judges it itself: a body of the
		// module at each caller's source where the trace sees every argument (judgedAtCallers),
		// else as a source of its own; a library by design. Linked code no check reads, and a
		// library that wraps the value, are among what oneWayIn does not see.
		if rawType(param) {
			return "", nil
		}
	}
	bodies, unread := s.heldBodies(call.Fun)
	if !unread && !slices.ContainsFunc(bodies, func(body *lockFunction) bool {
		return body.sig == nil || index-offset >= body.sig.Params().Len() || body.sig.Variadic() && index-offset >= body.sig.Params().Len()-1
	}) {
		return "", nil
	}
	if f := s.called(call.Fun); f != nil {
		return "passed to " + f.FullName() + ", whose body the trace does not follow", call
	}
	return "passed to " + types.ExprString(call.Fun) + ", a function value the trace does not follow", call
}

// heldBodies are the bodies a call of fun runs in the server's program, and whether fun may hold a
// function the trace cannot read. A variable holds the functions an assignment, a declaration or a
// struct literal, keyed or not, gives it, nil holding none; a function-typed field only those the
// server's code (linked) gives it, so one the server never assigns holds nothing, and a value
// passed to it reaches no code. A variable given a call's result in a tuple, or one other than a
// field assigned nothing, as a parameter, may hold a function the trace cannot read.
func (s *writeGuardGraph) heldBodies(fun ast.Expr) (bodies []*lockFunction, unread bool) {
	seen := map[*types.Var]bool{}
	var hold func(ast.Expr)
	hold = func(e ast.Expr) {
		v := s.variable(e)
		if v == nil {
			found := s.bodies(e)
			bodies = append(bodies, found...)
			unread = unread || len(found) == 0
			return
		}
		if seen[v] {
			return
		}
		seen[v] = true
		server := func(n ast.Node) bool { return !v.IsField() || s.linked[s.packageAt(n.Pos())] }
		values := s.values[v]
		unread = unread || !v.IsField() && len(values) == 0
		for _, result := range s.results[v] {
			unread = unread || server(result.call)
		}
		for _, value := range values {
			if server(value) && !s.info.Types[value].IsNil() {
				hold(value)
			}
		}
	}
	hold(fun)
	return bodies, unread
}

// passesTo reports whether call passes its arguments to param's function in the server's program:
// a call through a function value does only where that value holds the function (heldBodies).
func (s *writeGuardGraph) passesTo(call *ast.CallExpr, param *types.Var) bool {
	if s.variable(call.Fun) == nil {
		return true
	}
	bodies, _ := s.heldBodies(call.Fun)
	return slices.ContainsFunc(bodies, func(body *lockFunction) bool {
		return body.sig != nil && slices.Contains(slices.Collect(body.sig.Params().Variables()), param)
	})
}
