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

func exemptStore(path string) bool { return path == guardStore || path == guardRegistry }

func (s *writeGuardGraph) functionsUsedAsValues() map[*types.Func]bool {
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
		if recv := f.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
			for _, body := range s.funcTargets(f) {
				if body.object != nil {
					valued[body.object.Origin()] = true
				}
			}
		}
	}
	return valued
}

func (s *writeGuardGraph) paramsJudgedAtCallers() map[*types.Var]bool {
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
		if fn.object == nil || s.valuedFunctions[fn.object.Origin()] {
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

type guardSpan struct {
	start, end token.Pos
	fn         *lockFunction
	parent     int
}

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

type guardFile struct {
	start, end token.Pos
	path       string
}

func filesOf(sources []moduleSource) []guardFile {
	files := make([]guardFile, 0, len(sources))
	for _, source := range sources {
		files = append(files, guardFile{source.file.FileStart, source.file.FileEnd, source.importPath})
	}
	slices.SortFunc(files, func(a, b guardFile) int { return cmp.Compare(a.start, b.start) })
	return files
}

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

type guardResult struct {
	call  *ast.CallExpr
	index int
}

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

type guardJudge struct {
	outside         func(token.Pos) bool
	assignmentsOnly bool
}

type guardTrace struct {
	guardJudge
	held    map[*types.Var]guardFlow
	results map[guardResult]guardFlow
	walks   map[guardMethodWalk]guardFlow
}

func (j guardJudge) trace() *guardTrace {
	return &guardTrace{j, map[*types.Var]guardFlow{}, map[guardResult]guardFlow{}, map[guardMethodWalk]guardFlow{}}
}

func (t *guardTrace) made(n ast.Node) (origin ast.Node, covered bool) {
	if t.outside != nil && t.outside(n.Pos()) {
		return nil, true
	}
	return n, false
}

func (t *guardTrace) madeFrom(n, from ast.Node, covered bool) (ast.Node, bool) {
	if from == nil {
		return nil, covered
	}
	return t.made(n)
}

type guardFlow struct {
	origin  ast.Node
	covered bool
}

func (f *guardFlow) add(origin ast.Node, covered bool) bool {
	f.origin, f.covered = origin, f.covered || covered
	return origin != nil
}

func isRawPoolType(typ string) bool {
	return typ != sharedPool && poolStatementReceivers[typ] || typ == guardStore+".RawPool"
}

func rawType(t types.Type) bool { return isRawPoolType(guardType(t)) }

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
	if assertion, ok := expr.(*ast.TypeAssertExpr); ok {
		origin, covered := s.rawOrigin(assertion.X, t)
		if origin != nil || covered || !raw {
			return origin, covered
		}
		return t.made(assertion)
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
			if len(ret.Results) == 0 && body.sig != nil && index < body.sig.Results().Len() {
				named := s.heldFlow(body.sig.Results().At(index), t)
				if flow.add(named.origin, named.covered) {
					return flow.origin, false
				}
				continue
			}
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

type guardMethodWalk struct {
	v     *types.Var
	name  string
	index int
}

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

type guardPos token.Pos

func (p guardPos) Pos() token.Pos { return token.Pos(p) }
func (p guardPos) End() token.Pos { return token.Pos(p) }

func (s *writeGuardGraph) rawEscapes(checked []*lockFunction, reached map[*lockFunction]bool, judgeFor func(*lockFunction) guardJudge, reasons map[guardSite]string) []guardDiagnostic {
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
			reason, excepted := reasons[s.fieldSite(at)]
			excepted = excepted && !reached[source]
			if excepted && strings.TrimSpace(reason) != "" {
				return true
			}
			why := fmt.Sprintf("raw pgx value %s (%s) escapes the trace at %s: %s",
				types.ExprString(e), types.TypeString(t, qualifier), s.line(fn.source, at), how)
			if excepted {
				why = "missing reason for " + why
			}
			out = append(out, guardDiagnostic{source, origin, why})
			return true
		})
	}
	return out
}

func (s *writeGuardGraph) fieldSite(at ast.Node) guardSite {
	call, ok := at.(*ast.CallExpr)
	if !ok {
		return guardSite{}
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return guardSite{}
	}
	selection := s.info.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal || selection.Obj().Pkg() == nil {
		return guardSite{}
	}
	recv := types.Unalias(selection.Recv())
	if p, ok := recv.(*types.Pointer); ok {
		recv = types.Unalias(p.Elem())
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return guardSite{}
	}
	return guardSite{strings.TrimPrefix(selection.Obj().Pkg().Path(), guardDispatch), named.Obj().Name() + "." + selection.Obj().Name()}
}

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
	case *ast.IndexExpr:
		if p.Index == child {
			return "used as a map key", p
		}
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

func (s *writeGuardGraph) passesTo(call *ast.CallExpr, param *types.Var) bool {
	if s.variable(call.Fun) == nil {
		return true
	}
	bodies, _ := s.heldBodies(call.Fun)
	return slices.ContainsFunc(bodies, func(body *lockFunction) bool {
		return body.sig != nil && slices.Contains(slices.Collect(body.sig.Params().Variables()), param)
	})
}
