package storesites

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func obligations(sites []Site) []register.Obligation {
	out := make([]register.Obligation, len(sites))
	for i, site := range sites {
		out[i] = register.Obligation{Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI, Origin: site.Origin, Runtime: site.Runtime}
	}
	return out
}

// IndexAnalyzer runs the register rule and returns its exact matched source origins at each root.
func IndexAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	analyzer := newAnalyzer(list, roots)
	judge := analyzer.Run
	analyzer.ResultType = reflect.TypeFor[*register.Index]()
	analyzer.Run = func(pass *analysis.Pass) (any, error) {
		if _, err := judge(pass); err != nil {
			return (*register.Index)(nil), err
		}
		if !slices.Contains(roots, pass.Pkg.Path()) {
			return (*register.Index)(nil), nil
		}
		index := &register.Index{Version: register.IndexVersion}
		closure := pass.ResultOf[analyzer.Requires[0]].(*census)
		for _, pkg := range closure.Packages {
			index.Packages = append(index.Packages, pkg.Path)
			index.Calls = append(index.Calls, pkg.Calls...)
			var entries []register.Site
			for _, entry := range list.Sites {
				if entry.Package == pkg.Path {
					entries = append(entries, entry)
				}
			}
			matches, _ := register.Match(obligations(pkg.Sites), entries)
			for i, site := range pkg.Sites {
				indexed := register.IndexedSite{Package: pkg.Path, Function: site.Function, Call: site.Call, Origin: site.Origin, Runtime: site.Runtime, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI}
				for _, matched := range matches[i] {
					indexed.Keys = append(indexed.Keys, entries[matched].SiteKey)
				}
				index.Sites = append(index.Sites, indexed)
			}
		}
		return index, nil
	}
	return analyzer
}

type methodBinding struct {
	origin     token.Pos
	target     *types.Func
	literal    *ast.FuncLit
	parameter  *types.Var
	source     register.Source
	methodExpr bool
	invoked    []register.Invocation
	guards     []register.Guard
}

type methodBindings map[types.Object]methodBinding

type bindingState struct {
	values    methodBindings
	booleans  map[types.Object]register.Boolean
	guards    []register.Guard
	uncertain bool
	returned  bool
	effects   []callbackInvocation
	repeated  bool
}

type callbackInvocation struct {
	Parameter int
	Frames    []register.Invocation
	Guards    []register.Guard
	Uncertain bool
	Returned  bool
}

type callbackExit struct {
	Effects   []callbackInvocation
	Guards    []register.Guard
	Uncertain bool
	Repeated  bool
}

func (f *finder) sourceAt(pos token.Pos, function string) register.Source {
	at, _ := report.SiteOf(f.pass, pos)
	return register.Source{Package: f.pass.Pkg.Path(), Function: function, Origin: register.Origin{Path: at.Path, Line: at.Line, Column: at.Column}}
}

func (f *finder) invocationAt(call *ast.CallExpr, function string) register.Invocation {
	at, _ := report.SiteOf(f.pass, call.Lparen)
	return register.Invocation{Package: f.pass.Pkg.Path(), Function: function, Path: at.Path, Line: at.Line, EndLine: at.Line}
}

func (f *finder) boundMethod(expr ast.Expr, state bindingState, function string) methodBinding {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if fn, ok := f.pass.TypesInfo.ObjectOf(expr).(*types.Func); ok {
			return methodBinding{origin: expr.Pos(), target: fn.Origin(), source: f.sourceAt(expr.Pos(), function)}
		}
		return state.values[f.pass.TypesInfo.ObjectOf(expr)]
	case *ast.SelectorExpr:
		if fn, ok := f.pass.TypesInfo.Uses[expr.Sel].(*types.Func); ok {
			selection := f.pass.TypesInfo.Selections[expr]
			return methodBinding{origin: expr.Sel.Pos(), target: fn.Origin(), source: f.sourceAt(expr.Sel.Pos(), function), methodExpr: selection != nil && selection.Kind() == types.MethodExpr}
		}
	case *ast.FuncLit:
		return methodBinding{literal: expr}
	case *ast.IndexExpr:
		return f.boundMethod(expr.X, state, function)
	case *ast.IndexListExpr:
		return f.boundMethod(expr.X, state, function)
	case *ast.CallExpr:
		binding := f.boundMethod(expr.Fun, state, function)
		if binding.target == nil {
			return methodBinding{}
		}
		var result methodBinding
		for _, returned := range f.callbackCalls(binding.target, nil) {
			if !returned.Returned || returned.Parameter < 0 {
				continue
			}
			argument := returned.Parameter
			if binding.methodExpr {
				argument++
			}
			if argument >= len(expr.Args) {
				continue
			}
			actual := f.boundMethod(expr.Args[argument], state, function)
			guards, possible := f.instantiatedGuards(returned.Guards, binding.target, binding, expr, state, function)
			if !possible {
				continue
			}
			actual.invoked = append(slices.Clone(returned.Frames), actual.invoked...)
			actual.guards = guards
			if result.origin.IsValid() && !reflect.DeepEqual(result, actual) {
				return methodBinding{}
			}
			result = actual
		}
		return result
	}
	return methodBinding{}
}

func copyBindingState(state bindingState) bindingState {
	state.values = maps.Clone(state.values)
	state.booleans = maps.Clone(state.booleans)
	state.guards = slices.Clone(state.guards)
	state.effects = slices.Clone(state.effects)
	return state
}

func addGuard(guards []register.Guard, value register.Boolean, want bool) ([]register.Guard, bool) {
	if value.Negated {
		value.Negated, want = false, !want
	}
	if value.Known {
		return guards, value.Value == want
	}
	for _, guard := range guards {
		if guard.Boolean == value {
			return guards, guard.Value == want
		}
	}
	return append(slices.Clone(guards), register.Guard{Boolean: value, Value: want}), true
}

func (f *finder) boolean(expr ast.Expr, state bindingState, function string) register.Boolean {
	if value := f.pass.TypesInfo.Types[expr].Value; value != nil && value.Kind() == constant.Bool {
		return register.Boolean{Known: true, Value: constant.BoolVal(value), Parameter: -1}
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if value, ok := state.booleans[f.pass.TypesInfo.ObjectOf(expr)]; ok {
			return value
		}
	case *ast.UnaryExpr:
		if expr.Op == token.NOT {
			value := f.boolean(expr.X, state, function)
			if value.Known {
				value.Value = !value.Value
			} else {
				value.Negated = !value.Negated
			}
			return value
		}
	case *ast.BinaryExpr:
		left, right := f.boolean(expr.X, state, function), f.boolean(expr.Y, state, function)
		if expr.Op == token.EQL || expr.Op == token.NEQ {
			if left.Known {
				left, right = right, left
			}
			if right.Known {
				if right.Value == (expr.Op == token.NEQ) {
					if left.Known {
						left.Value = !left.Value
					} else {
						left.Negated = !left.Negated
					}
				}
				return left
			}
		}
		if expr.Op == token.LAND && (left.Known && !left.Value || right.Known && !right.Value) {
			return register.Boolean{Known: true, Parameter: -1}
		}
		if expr.Op == token.LOR && (left.Known && left.Value || right.Known && right.Value) {
			return register.Boolean{Known: true, Value: true, Parameter: -1}
		}
		if expr.Op == token.LAND && left.Known || expr.Op == token.LOR && left.Known {
			return right
		}
		if expr.Op == token.LAND && right.Known || expr.Op == token.LOR && right.Known {
			return left
		}
	}
	source := f.sourceAt(expr.Pos(), function)
	return register.Boolean{Package: source.Package, Function: source.Function, Origin: source.Origin, Parameter: -1}
}

func booleanType(t types.Type) bool {
	basic, ok := commonUnderlying(t).(*types.Basic)
	return ok && basic.Info()&types.IsBoolean != 0
}

func (f *finder) initialBindings(fn *types.Func) bindingState {
	state := bindingState{values: methodBindings{}, booleans: map[types.Object]register.Boolean{}}
	function := functionName(f.decls[fn])
	for i := range fn.Signature().Params().Len() {
		parameter := fn.Signature().Params().At(i)
		if _, ok := commonUnderlying(parameter.Type()).(*types.Signature); ok {
			state.values[parameter] = methodBinding{parameter: parameter}
		}
		if booleanType(parameter.Type()) {
			source := f.sourceAt(parameter.Pos(), function)
			state.booleans[parameter] = register.Boolean{Package: source.Package, Function: function, Origin: source.Origin, Parameter: i}
		}
	}
	return state
}

type bindingWalk struct {
	f          *finder
	parameters map[*types.Var]int
	function   string
	observe    func(*ast.CallExpr, bindingState, []register.Invocation)
	active     map[*ast.FuncLit]bool
	guarded    map[ast.Expr]bool
}

func (w *bindingWalk) run(body *ast.BlockStmt, initial bindingState, callers []register.Invocation) []bindingState {
	graph := cfg.New(body, func(call *ast.CallExpr) bool {
		builtin, ok := typeutil.Callee(w.f.pass.TypesInfo, call).(*types.Builtin)
		return !ok || builtin.Name() != "panic"
	})
	if w.guarded == nil {
		w.guarded = map[ast.Expr]bool{}
	}
	ast.Inspect(body, func(node ast.Node) bool {
		branch, ok := node.(*ast.IfStmt)
		if !ok {
			return true
		}
		if w.callableEffect(branch.Body) || branch.Else != nil && w.callableEffect(branch.Else) {
			w.guarded[branch.Cond] = true
		}
		return true
	})
	type pending struct {
		block *cfg.Block
		state bindingState
	}
	queue := []pending{{graph.Blocks[0], initial}}
	before := make([][]bindingState, len(graph.Blocks))
	const maxStatesPerBlock = 64
	var exits []bindingState
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		if slices.ContainsFunc(before[item.block.Index], func(known bindingState) bool { return reflect.DeepEqual(known, item.state) }) {
			continue
		}
		if len(before[item.block.Index]) >= maxStatesPerBlock {
			item.state.uncertain = true
			if slices.ContainsFunc(before[item.block.Index], func(known bindingState) bool { return known.uncertain }) {
				continue
			}
		}
		before[item.block.Index] = append(before[item.block.Index], item.state)
		states := []bindingState{copyBindingState(item.state)}
		for _, node := range item.block.Nodes {
			var next []bindingState
			for _, state := range states {
				next = append(next, w.node(node, state, callers)...)
			}
			states = next
		}
		for _, state := range states {
			if len(item.block.Succs) == 0 {
				exits = append(exits, state)
			}
			for i, successor := range item.block.Succs {
				out := copyBindingState(state)
				if len(item.block.Succs) == 2 && len(item.block.Nodes) > 0 {
					if condition, ok := item.block.Nodes[len(item.block.Nodes)-1].(ast.Expr); ok && w.guarded[condition] && booleanType(w.f.pass.TypesInfo.TypeOf(condition)) {
						var possible bool
						out.guards, possible = addGuard(out.guards, w.f.boolean(condition, out, w.function), i == 0)
						if !possible {
							continue
						}
					}
				}
				queue = append(queue, pending{successor, out})
			}
		}
	}
	return exits
}

func (w *bindingWalk) callableEffect(node ast.Node) bool {
	effect := false
	ast.Inspect(node, func(node ast.Node) bool {
		if effect {
			return false
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				_, callable := commonUnderlying(w.f.pass.TypesInfo.TypeOf(left)).(*types.Signature)
				effect = effect || callable || booleanType(w.f.pass.TypesInfo.TypeOf(left))
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				_, callable := commonUnderlying(w.f.pass.TypesInfo.TypeOf(name)).(*types.Signature)
				effect = effect || callable || booleanType(w.f.pass.TypesInfo.TypeOf(name))
			}
		case *ast.CallExpr:
			if _, direct := typeutil.Callee(w.f.pass.TypesInfo, node).(*types.Func); !direct {
				_, effect = commonUnderlying(w.f.pass.TypesInfo.TypeOf(node.Fun)).(*types.Signature)
			}
			for _, argument := range node.Args {
				if _, callable := commonUnderlying(w.f.pass.TypesInfo.TypeOf(argument)).(*types.Signature); callable {
					effect = true
				}
			}
		}
		return true
	})
	return effect
}

func (w *bindingWalk) literal(binding methodBinding, call *ast.CallExpr, state bindingState, callers []register.Invocation, separate bool) []bindingState {
	if w.active[binding.literal] {
		state.uncertain = true
		return []bindingState{state}
	}
	w.active[binding.literal] = true
	defer delete(w.active, binding.literal)
	signature, _ := w.f.pass.TypesInfo.TypeOf(binding.literal).(*types.Signature)
	inner := copyBindingState(state)
	if signature != nil && call != nil {
		for i := 0; i < signature.Params().Len() && i < len(call.Args); i++ {
			parameter := signature.Params().At(i)
			inner.values[parameter] = w.f.boundMethod(call.Args[i], state, w.function)
			if booleanType(parameter.Type()) {
				inner.booleans[parameter] = w.f.boolean(call.Args[i], state, w.function)
			}
		}
	}
	path := callers
	if call != nil && !separate {
		path = append([]register.Invocation{w.f.invocationAt(call, w.function)}, callers...)
	}
	out := w.run(binding.literal.Body, inner, path)
	if separate {
		return []bindingState{state}
	}
	return out
}

func (w *bindingWalk) expr(expr ast.Expr, state bindingState, callers []register.Invocation) []bindingState {
	if expr == nil {
		return []bindingState{state}
	}
	expr = ast.Unparen(expr)
	if _, literal := expr.(*ast.FuncLit); literal {
		return []bindingState{state}
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		states := w.expr(call.Fun, state, callers)
		for _, argument := range call.Args {
			var next []bindingState
			for _, current := range states {
				next = append(next, w.expr(argument, current, callers)...)
			}
			states = next
		}
		var out []bindingState
		for _, current := range states {
			w.observe(call, current, callers)
			binding := w.f.boundMethod(call.Fun, current, w.function)
			if parameter, ok := w.parameters[binding.parameter]; ok && !current.returned {
				frames := append(slices.Clone(binding.invoked), w.f.invocationAt(call, w.function))
				frames = append(frames, callers...)
				current = appendCallbackEffect(current, callbackInvocation{Parameter: parameter, Frames: frames})
			}
			if binding.literal != nil {
				out = append(out, w.literal(binding, call, current, callers, false)...)
				continue
			}
			currentStates := w.applyCallbackExits(binding, call, current, callers)
			out = append(out, currentStates...)
		}
		return out
	}
	states := []bindingState{state}
	ast.Inspect(expr, func(node ast.Node) bool {
		if node == expr {
			return true
		}
		child, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		var next []bindingState
		for _, current := range states {
			next = append(next, w.expr(child, current, callers)...)
		}
		states = next
		return false
	})
	return states
}

func (w *bindingWalk) node(node ast.Node, state bindingState, callers []register.Invocation) []bindingState {
	var left, right []ast.Expr
	switch node := node.(type) {
	case *ast.AssignStmt:
		left, right = node.Lhs, node.Rhs
	case *ast.ValueSpec:
		for _, name := range node.Names {
			left = append(left, name)
		}
		right = node.Values
	case *ast.ExprStmt:
		return w.expr(node.X, state, callers)
	case ast.Expr:
		return w.expr(node, state, callers)
	case *ast.GoStmt:
		binding := w.f.boundMethod(node.Call.Fun, state, w.function)
		if binding.literal != nil {
			w.literal(binding, node.Call, state, callers, true)
			return []bindingState{state}
		}
		return w.expr(node.Call, state, callers)
	case *ast.DeferStmt:
		binding := w.f.boundMethod(node.Call.Fun, state, w.function)
		if binding.literal != nil {
			w.literal(binding, node.Call, state, callers, true)
			return []bindingState{state}
		}
		return w.expr(node.Call, state, callers)
	case *ast.ReturnStmt:
		states := []bindingState{state}
		for _, result := range node.Results {
			var next []bindingState
			for _, current := range states {
				binding := w.f.boundMethod(result, current, w.function)
				if binding.literal != nil {
					inner := copyBindingState(current)
					inner.returned = true
					w.literal(binding, nil, inner, callers, true)
				}
				next = append(next, w.expr(result, current, callers)...)
			}
			states = next
		}
		return states
	default:
		states := []bindingState{state}
		ast.Inspect(node, func(child ast.Node) bool {
			expr, ok := child.(ast.Expr)
			if !ok {
				return true
			}
			var next []bindingState
			for _, current := range states {
				next = append(next, w.expr(expr, current, callers)...)
			}
			states = next
			return false
		})
		return states
	}
	states := []bindingState{state}
	for _, expr := range right {
		var next []bindingState
		for _, current := range states {
			next = append(next, w.expr(expr, current, callers)...)
		}
		states = next
	}
	for i := range states {
		current := copyBindingState(states[i])
		values := make([]methodBinding, len(left))
		booleans := make([]register.Boolean, len(left))
		for j := range left {
			if len(left) == len(right) {
				values[j] = w.f.boundMethod(right[j], current, w.function)
				booleans[j] = w.f.boolean(right[j], current, w.function)
			}
		}
		for j, expr := range left {
			if id, ok := expr.(*ast.Ident); ok {
				object := w.f.pass.TypesInfo.ObjectOf(id)
				current.values[object] = values[j]
				if booleanType(w.f.pass.TypesInfo.TypeOf(expr)) {
					current.booleans[object] = booleans[j]
				}
			}
		}
		states[i] = current
	}
	return states
}

func (f *finder) readBindings(fn *types.Func, observe func(*ast.CallExpr, bindingState, []register.Invocation)) []bindingState {
	parameters := map[*types.Var]int{}
	for i := range fn.Signature().Params().Len() {
		parameters[fn.Signature().Params().At(i)] = i
	}
	walk := bindingWalk{f: f, parameters: parameters, function: functionName(f.decls[fn]), observe: observe, active: map[*ast.FuncLit]bool{}}
	return walk.run(f.decls[fn].Body, f.initialBindings(fn), nil)
}

func (f *finder) substituteBoolean(value register.Boolean, callee *types.Func, binding methodBinding, call *ast.CallExpr, state bindingState, function string) register.Boolean {
	if value.Known || value.Parameter < 0 || callee.Pkg() == nil || value.Package != callee.Pkg().Path() || value.Function != callableName(callee) {
		return value
	}
	index := value.Parameter
	if binding.methodExpr {
		index++
	}
	if index >= len(call.Args) {
		return value
	}
	actual := f.boolean(call.Args[index], state, function)
	if value.Negated {
		if actual.Known {
			actual.Value = !actual.Value
		} else {
			actual.Negated = !actual.Negated
		}
	}
	return actual
}

func callableName(fn *types.Func) string {
	name := fn.FullName()
	if fn.Signature().Recv() != nil {
		receiver := fn.Signature().Recv().Type()
		pointer := false
		if ptr, ok := receiver.(*types.Pointer); ok {
			pointer, receiver = true, ptr.Elem()
		}
		if named, ok := receiver.(*types.Named); ok {
			if pointer {
				return "(*" + named.Obj().Name() + ")." + fn.Name()
			}
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	if fn.Pkg() != nil && len(name) > len(fn.Pkg().Path()) {
		return name[len(fn.Pkg().Path())+1:]
	}
	return fn.Name()
}

func (f *finder) instantiatedGuards(guards []register.Guard, callee *types.Func, binding methodBinding, call *ast.CallExpr, state bindingState, function string) ([]register.Guard, bool) {
	out := slices.Clone(state.guards)
	for _, guard := range guards {
		var possible bool
		out, possible = addGuard(out, f.substituteBoolean(guard.Boolean, callee, binding, call, state, function), guard.Value)
		if !possible {
			return nil, false
		}
	}
	return out, true
}

func (f *finder) callbackCalls(fn *types.Func, visiting map[*types.Func]bool) []callbackInvocation {
	if known, complete := f.callbacks[fn]; complete {
		return known
	}
	if f.callbacksActive[fn] {
		return nil
	}
	if f.callbacksActive == nil {
		f.callbacksActive = map[*types.Func]bool{}
	}
	f.callbacksActive[fn] = true
	defer delete(f.callbacksActive, fn)
	if visiting[fn] {
		return nil
	}
	decl := f.decls[fn]
	if decl == nil {
		var fact funcFact
		if fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) && f.pass.ImportObjectFact(fn, &fact) {
			f.callbacks[fn] = fact.Invocations
			if f.callbackExits == nil {
				f.callbackExits = map[*types.Func][]callbackExit{}
			}
			f.callbackExits[fn] = fact.Exits
			return fact.Invocations
		}
		return nil
	}
	callable := false
	for i := range fn.Signature().Params().Len() {
		if _, ok := commonUnderlying(fn.Signature().Params().At(i).Type()).(*types.Signature); ok {
			callable = true
			break
		}
	}
	if !callable {
		f.callbacks[fn] = nil
		return nil
	}
	if visiting == nil {
		visiting = map[*types.Func]bool{}
	}
	visiting[fn] = true
	defer delete(visiting, fn)
	var out []callbackInvocation
	add := func(binding methodBinding, frames []register.Invocation, guards []register.Guard, uncertain, returned bool) {
		parameter := -1
		if binding.parameter != nil {
			for i := range fn.Signature().Params().Len() {
				if fn.Signature().Params().At(i) == binding.parameter {
					parameter = i
				}
			}
		}
		if parameter < 0 {
			return
		}
		item := callbackInvocation{Parameter: parameter, Frames: frames, Guards: slices.Clone(guards), Uncertain: uncertain, Returned: returned}
		if !slices.ContainsFunc(out, func(known callbackInvocation) bool { return reflect.DeepEqual(known, item) }) {
			out = append(out, item)
		}
	}
	exits := f.readBindings(fn, func(call *ast.CallExpr, state bindingState, callers []register.Invocation) {
		frame := f.invocationAt(call, functionName(decl))
		binding := f.boundMethod(call.Fun, state, functionName(decl))
		path := append([]register.Invocation{frame}, callers...)
		path = append(slices.Clone(binding.invoked), path...)
		if binding.parameter != nil {
			add(binding, path, state.guards, state.uncertain, state.returned)
		}
		if binding.target == nil {
			return
		}
		if _, native := f.methods[binding.target.FullName()]; native {
			return
		}
		for _, forwarded := range f.callbackCalls(binding.target, visiting) {
			if forwarded.Returned {
				continue
			}
			guards, possible := f.instantiatedGuards(forwarded.Guards, binding.target, binding, call, state, functionName(decl))
			if !possible {
				continue
			}
			frames := append(slices.Clone(forwarded.Frames), path...)
			if forwarded.Parameter < 0 {
				continue
			}
			argument := forwarded.Parameter
			if binding.methodExpr {
				argument++
			}
			if argument < len(call.Args) {
				actual := f.boundMethod(call.Args[argument], state, functionName(decl))
				frames = append(slices.Clone(actual.invoked), frames...)
				add(actual, frames, guards, state.uncertain || forwarded.Uncertain, state.returned)
			}
		}
	})
	if f.callbackExits == nil {
		f.callbackExits = map[*types.Func][]callbackExit{}
	}
	for _, state := range exits {
		exit := callbackExit{Effects: state.effects, Guards: state.guards, Uncertain: state.uncertain, Repeated: state.repeated}
		if !slices.ContainsFunc(f.callbackExits[fn], func(known callbackExit) bool { return reflect.DeepEqual(known, exit) }) {
			f.callbackExits[fn] = append(f.callbackExits[fn], exit)
		}
	}
	f.callbacks[fn] = out
	return out
}

func (f *finder) runtimeLocations(files []*ast.File) map[token.Pos][]register.Location {
	locations := map[token.Pos][]register.Location{}
	record := func(pos token.Pos, location register.Location) {
		if pos.IsValid() && !slices.ContainsFunc(locations[pos], func(known register.Location) bool { return reflect.DeepEqual(known, location) }) {
			locations[pos] = append(locations[pos], location)
		}
	}
	for fn, decl := range f.decls {
		function := functionName(decl)
		f.readBindings(fn, func(call *ast.CallExpr, state bindingState, callers []register.Invocation) {
			frame := f.invocationAt(call, function)
			location := register.Location{Path: frame.Path, Line: frame.Line, EndLine: frame.EndLine, Package: frame.Package, Function: function, Callers: callers, Guards: state.guards, Uncertain: state.uncertain}
			direct := location
			direct.Uncertain = false
			direct.Callers = nil
			record(call.Lparen, direct)
			binding := f.boundMethod(call.Fun, state, function)
			if binding.origin.IsValid() {
				bound := location
				bound.Binding = &binding.source
				bound.Invoked = binding.invoked
				var possible bool
				bound.Guards, possible = mergeBindingGuards(state.guards, binding.guards)
				if possible {
					record(binding.origin, bound)
				}
			}
			if binding.target == nil {
				return
			}
			callee := binding.target
			if callee.Pkg() != nil && report.InModule(callee.Pkg().Path()) {
				context := register.Call{At: frame, Package: callee.Pkg().Path(), Function: callableName(callee), Guards: state.guards}
				for i := range callee.Signature().Params().Len() {
					argument := i
					if binding.methodExpr {
						argument++
					}
					if argument < len(call.Args) && booleanType(callee.Signature().Params().At(i).Type()) {
						context.Arguments = append(context.Arguments, register.BooleanArgument{Parameter: i, Boolean: f.boolean(call.Args[argument], state, function)})
					}
				}
				if !slices.ContainsFunc(f.callContexts, func(known register.Call) bool { return reflect.DeepEqual(known, context) }) {
					f.callContexts = append(f.callContexts, context)
				}
			}
			for _, forwarded := range f.callbackCalls(callee, nil) {
				if forwarded.Parameter < 0 || forwarded.Returned {
					continue
				}
				argument := forwarded.Parameter
				if binding.methodExpr {
					argument++
				}
				if argument >= len(call.Args) {
					continue
				}
				actual := f.boundMethod(call.Args[argument], state, function)
				if !actual.origin.IsValid() {
					continue
				}
				guards, possible := f.instantiatedGuards(forwarded.Guards, callee, binding, call, state, function)
				if !possible {
					continue
				}
				guards, possible = mergeBindingGuards(guards, actual.guards)
				if !possible {
					continue
				}
				forward := location
				forward.Invoked = append(slices.Clone(actual.invoked), forwarded.Frames...)
				forward.Guards, forward.Binding = guards, &actual.source
				forward.Uncertain = forward.Uncertain || forwarded.Uncertain
				record(actual.origin, forward)
			}
		})
	}
	for _, decl := range f.decls {
		function := functionName(decl)
		ast.Inspect(decl.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(locations[call.Lparen]) != 0 {
				return true
			}
			if _, direct := typeutil.Callee(f.pass.TypesInfo, call).(*types.Func); direct {
				frame := f.invocationAt(call, function)
				record(call.Lparen, register.Location{Path: frame.Path, Line: frame.Line, EndLine: frame.EndLine, Package: frame.Package, Function: function})
			}
			return true
		})
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				ast.Inspect(gen, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						frame := f.invocationAt(call, packageLevel)
						record(call.Lparen, register.Location{Path: frame.Path, Line: frame.Line, EndLine: frame.EndLine})
					}
					return true
				})
			}
		}
	}
	return locations
}

func mergeBindingGuards(first, second []register.Guard) ([]register.Guard, bool) {
	out := slices.Clone(first)
	for _, guard := range second {
		var possible bool
		out, possible = addGuard(out, guard.Boolean, guard.Value)
		if !possible {
			return nil, false
		}
	}
	return out, true
}

func appendCallbackEffect(state bindingState, effect callbackInvocation) bindingState {
	state = copyBindingState(state)
	if len(state.effects) > 0 && reflect.DeepEqual(state.effects[len(state.effects)-1], effect) {
		state.repeated = true
		return state
	}
	last := -1
	count := 0
	for i, existing := range state.effects {
		if reflect.DeepEqual(existing, effect) {
			last = i
			count++
		}
	}
	if count >= 2 {
		state.repeated = true
		state.effects = slices.Delete(state.effects, last, last+1)
	}
	state.effects = append(state.effects, effect)
	return state
}

func (w *bindingWalk) applyCallbackExits(binding methodBinding, call *ast.CallExpr, current bindingState, callers []register.Invocation) []bindingState {
	if binding.target == nil {
		return []bindingState{current}
	}
	w.f.callbackCalls(binding.target, nil)
	exits := w.f.callbackExits[binding.target]
	if len(exits) == 0 {
		return []bindingState{current}
	}
	hasEffect := false
	for _, exit := range exits {
		for _, effect := range exit.Effects {
			argument := effect.Parameter
			if binding.methodExpr {
				argument++
			}
			if argument < 0 || argument >= len(call.Args) {
				continue
			}
			actual := w.f.boundMethod(call.Args[argument], current, w.function)
			if actual.literal != nil || !current.returned && actual.parameter != nil {
				hasEffect = true
				break
			}
		}
		if hasEffect {
			break
		}
	}
	if !hasEffect {
		return []bindingState{current}
	}
	at := w.f.invocationAt(call, w.function)
	var out []bindingState
	for _, exit := range exits {
		guards, possible := w.f.instantiatedGuards(exit.Guards, binding.target, binding, call, current, w.function)
		if !possible {
			continue
		}
		states := []bindingState{copyBindingState(current)}
		states[0].guards = guards
		states[0].uncertain = states[0].uncertain || exit.Uncertain
		states[0].repeated = states[0].repeated || exit.Repeated
		for _, effect := range exit.Effects {
			argument := effect.Parameter
			if binding.methodExpr {
				argument++
			}
			if argument < 0 || argument >= len(call.Args) {
				continue
			}
			var next []bindingState
			for _, state := range states {
				actual := w.f.boundMethod(call.Args[argument], current, w.function)
				path := append(slices.Clone(effect.Frames), at)
				path = append(slices.Clone(actual.invoked), path...)
				path = append(path, callers...)
				if parameter, ok := w.parameters[actual.parameter]; ok && !state.returned {
					next = append(next, appendCallbackEffect(state, callbackInvocation{Parameter: parameter, Frames: path}))
					continue
				}
				if actual.literal != nil {
					if exit.Repeated && w.callableEffect(actual.literal.Body) {
						state.uncertain = true
					}
					next = append(next, w.literal(actual, nil, state, path, false)...)
					continue
				}
				next = append(next, state)
			}
			states = next
		}
		for _, state := range states {
			if !slices.ContainsFunc(out, func(known bindingState) bool { return reflect.DeepEqual(known, state) }) {
				out = append(out, state)
			}
		}
	}
	if len(out) == 0 {
		return []bindingState{current}
	}
	return out
}
