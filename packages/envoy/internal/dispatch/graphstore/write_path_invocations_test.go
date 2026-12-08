package graphstore

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

// Calls have two effects: concrete invocations, and invocations of an input
// parameter (possibly a selected receiver field). The latter stay parametric
// until an actual caller supplies that input. Merely storing or returning a
// function creates neither effect.
type mapDependencyInvocations struct {
	graph      *callgraph.Graph
	dependency func(*ssa.Function) bool
	writer     func(*ssa.Function) bool
	// relevant is the closed reverse call set after adding runtime handoffs.
	// A handoff with an incomplete producer remains open. A complete set of
	// callback functions is linked to its caller before computing this set.
	relevant     map[*ssa.Function]bool
	runtimeSites map[ssa.CallInstruction]bool
	frames       map[mapInvocationKey]*mapInvocationFrame
	returning    map[ssa.CallInstruction]int
	loading      map[mapInvocationValue]int
	storing      map[mapInvocationValue]int
	following    map[mapInvocationValue]int
	active       map[mapInvocationTarget]bool
	reported     map[mapInvocationFailure]bool
	failures     []error
	writes       map[ssa.CallInstruction]bool
	effects      map[ssa.CallInstruction][]mapInvocationProjection
	globals      map[*ssa.Global][]ssa.Instruction
	arguments    map[mapInvocationArgKey]*mapInvocationArgs
	boxed        map[mapInvocationValue][]types.Type
	boxedRead    map[mapInvocationValue]bool
	blocks       map[*mapInvocationFrame]map[*ssa.BasicBlock]bool
	blockBusy    map[*mapInvocationFrame]int
	projected    map[mapProjectionKey]*mapProjectedValue
	zeroes       map[types.Type]*ssa.Const
	falseValue   *ssa.Const
	ranges       map[ssa.Value]ssa.Value
	calls        map[mapInvocationCall]*mapInvocationResult
	bodies       map[mapInvocationTarget]*mapInvocationResult
	produced     map[mapInvocationReturn]*mapInvocationProduced
	nilnesses    map[mapInvocationValue]mapNilness
	clock, low   int
	pass         int
	grown        bool
	collecting   []*mapInvocationResult
	producing    int
	nonwriters   map[ssa.CallInstruction]bool
	open         map[*ssa.Function]bool
	receivers    []types.Type
	packages     map[*types.Package]bool
	methods      map[*types.Func][]*ssa.Function
	contracts    map[mapInvocationMethod]bool
	// returns and callees index each function's Return instructions and its
	// call sites' VTA callees. Queries only read them, so no query clears them.
	returns map[*ssa.Function][]*ssa.Return
	callees map[*ssa.Function]map[ssa.CallInstruction][]*ssa.Function
}

type mapInvocationValue struct {
	value ssa.Value
	frame *mapInvocationFrame
}

type mapInvocationFrame struct {
	function     *ssa.Function
	args         []mapInvocationValue
	closure      *ssa.MakeClosure
	outer        *mapInvocationFrame
	origins      []mapInvocationOrigin
	originSet    map[mapInvocationOrigin]bool
	within       []*ssa.Function
	unknownOuter bool
	capture      bool
	originsRead  int
}

type mapInvocationOrigin struct {
	site   ssa.CallInstruction
	caller *mapInvocationFrame
}

type mapInvocationKey struct {
	site         ssa.CallInstruction
	caller       *mapInvocationFrame
	callee       *ssa.Function
	closure      *ssa.MakeClosure
	outer        *mapInvocationFrame
	runtime      bool
	arguments    *mapInvocationArgs
	unknownOuter bool
}

type mapInvocationArgs struct {
	value mapInvocationValue
	next  *mapInvocationArgs
}

type mapInvocationArgKey struct {
	value mapInvocationValue
	next  *mapInvocationArgs
}

type mapInvocationTarget struct {
	function *ssa.Function
	frame    *mapInvocationFrame
}

// Results belong to one call and its bound caller, not to a factory expression.
// Only complete results without residual input effects certify a source context.
type mapInvocationCall struct {
	site   ssa.CallInstruction
	caller *mapInvocationFrame
}

type mapInvocationResult struct {
	writes, residual, complete, done bool
	invoked                          []mapInvocationTarget
}

type mapInvocationReturn struct {
	mapInvocationCall
	index int
}

type mapInvocationProduced struct {
	values   []mapInvocationValue
	complete bool
}

type mapInvocationMethod struct {
	contract *types.Interface
	method   *types.Func
}

type mapProjectionKey struct {
	position token.Pos
	fields   string
}

type mapProjectedValue struct {
	ssa.Value
	effect mapInvocationProjection
}

type mapInvocationFailure struct {
	root  ssa.CallInstruction
	inner ssa.CallInstruction
}

// A projection names an exact unbound leaf, not a whole Phi containing one.
// The source layer applies the same parameter and field selection to its SQL
// call environment; no context-insensitive callback union is copied across.
type mapInvocationProjection struct {
	position      token.Pos
	fields        []string
	method        string
	bindArguments bool
	elements      bool
}

func newMapDependencyInvocations(graph *callgraph.Graph, dependency func(*ssa.Function) bool, writer func(*ssa.Function) bool, receivers []types.Type, repository map[*types.Package]bool) *mapDependencyInvocations {
	resolver := &mapDependencyInvocations{
		graph: graph, dependency: dependency, writer: writer, relevant: map[*ssa.Function]bool{},
		runtimeSites: map[ssa.CallInstruction]bool{},
		frames:       map[mapInvocationKey]*mapInvocationFrame{}, returning: map[ssa.CallInstruction]int{},
		loading: map[mapInvocationValue]int{}, storing: map[mapInvocationValue]int{},
		active: map[mapInvocationTarget]bool{}, reported: map[mapInvocationFailure]bool{},
		writes: map[ssa.CallInstruction]bool{}, effects: map[ssa.CallInstruction][]mapInvocationProjection{},
		globals: map[*ssa.Global][]ssa.Instruction{}, arguments: map[mapInvocationArgKey]*mapInvocationArgs{},
		following: map[mapInvocationValue]int{}, boxedRead: map[mapInvocationValue]bool{},
		boxed: map[mapInvocationValue][]types.Type{}, blocks: map[*mapInvocationFrame]map[*ssa.BasicBlock]bool{},
		blockBusy: map[*mapInvocationFrame]int{}, projected: map[mapProjectionKey]*mapProjectedValue{},
		zeroes: map[types.Type]*ssa.Const{}, falseValue: ssa.NewConst(constant.MakeBool(false), types.Typ[types.Bool]),
		ranges: map[ssa.Value]ssa.Value{}, calls: map[mapInvocationCall]*mapInvocationResult{},
		bodies: map[mapInvocationTarget]*mapInvocationResult{}, nonwriters: map[ssa.CallInstruction]bool{},
		produced: map[mapInvocationReturn]*mapInvocationProduced{}, nilnesses: map[mapInvocationValue]mapNilness{},
		open: map[*ssa.Function]bool{}, receivers: receivers, packages: repository,
		methods: map[*types.Func][]*ssa.Function{}, contracts: map[mapInvocationMethod]bool{},
		returns: map[*ssa.Function][]*ssa.Return{}, callees: map[*ssa.Function]map[ssa.CallInstruction][]*ssa.Function{},
	}
	var queue []*callgraph.Node
	for fn, node := range graph.Nodes {
		if fn == nil {
			continue
		}
		if fn.Signature.Recv() != nil {
			if method, ok := fn.Object().(*types.Func); ok {
				origin := method.Origin()
				resolver.methods[origin] = append(resolver.methods[origin], fn)
			}
		}
		// DebugRefs identify the range assignment by AST identity. An explicit
		// indexed expression is never accepted as a whole-collection read.
		syntax := fn.Syntax()
		if syntax != nil && !dependency(fn) {
			ast.Inspect(syntax, func(node ast.Node) bool {
				if _, nested := node.(*ast.FuncLit); nested && node != syntax {
					return false
				}
				loop, ok := node.(*ast.RangeStmt)
				if !ok || loop.Value == nil {
					return true
				}
				container, address := fn.ValueForExpr(loop.X)
				if container == nil || address {
					return true
				}
				value, address := fn.ValueForExpr(loop.Value)
				if value == nil || address {
					return true
				}
				for {
					switch converted := value.(type) {
					case *ssa.ChangeType:
						value = converted.X
					case *ssa.Convert:
						value = converted.X
					default:
						switch element := value.(type) {
						case *ssa.UnOp:
							if indexed, ok := element.X.(*ssa.IndexAddr); ok && element.Op == token.MUL && indexed.X == container {
								resolver.ranges[value] = container
							}
						case *ssa.Index:
							if element.X == container {
								resolver.ranges[value] = container
							}
						}
						return true
					}
				}
			})
		}
		if writer(fn) {
			resolver.relevant[fn] = true
			queue = append(queue, node)
		}
		// SSA Global.Referrers is intentionally nil. Index its actual uses once
		// so global cells are not mistaken for values with no producers.
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				var operands [8]*ssa.Value
				for _, operand := range instruction.Operands(operands[:0]) {
					if operand != nil {
						if global, ok := (*operand).(*ssa.Global); ok && !slices.Contains(resolver.globals[global], instruction) {
							resolver.globals[global] = append(resolver.globals[global], instruction)
						}
					}
				}
			}
		}
	}
	// Runtime calls are not ordinary VTA edges to their callbacks. Resolve
	// their producers first, then close reverse reachability over those extra
	// edges as well. Incomplete producers seed their callers, never a claim
	// that a callback is quiet. Complete closed callback cycles need no walk.
	handoffs := map[*ssa.Function][]ssa.CallInstruction{}
	for fn := range graph.Nodes {
		if fn == nil {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				site, ok := instruction.(ssa.CallInstruction)
				if !ok {
					continue
				}
				for _, callee := range resolver.candidates(site) {
					at := mapRuntimeCallback(callee)
					if at < 0 {
						continue
					}
					var values []mapInvocationValue
					var complete bool
					resolver.settle(func() {
						values, complete = resolver.values(site, mapInvocationValue{value: mapInvocationArgument(site, at)}, map[mapInvocationValue]int{})
					})
					for _, value := range values {
						if _, formal := resolver.projection(site, value, map[mapInvocationValue]bool{}); formal {
							complete = false
						} else if callback, _ := mapCallable(value); callback != nil {
							if !slices.Contains(handoffs[callback], site) {
								handoffs[callback] = append(handoffs[callback], site)
							}
						} else if !mapNilCallback(value.value) {
							complete = false
						}
					}
					if !complete {
						resolver.runtimeSites[site] = true
						if !resolver.relevant[fn] {
							resolver.relevant[fn] = true
							queue = append(queue, graph.Nodes[fn])
						}
					}
				}
			}
		}
	}
	for len(queue) > 0 {
		node := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, site := range handoffs[node.Func] {
			resolver.runtimeSites[site] = true
			if !resolver.relevant[site.Parent()] {
				resolver.relevant[site.Parent()] = true
				queue = append(queue, graph.Nodes[site.Parent()])
			}
		}
		for _, edge := range node.In {
			if !resolver.relevant[edge.Caller.Func] {
				resolver.relevant[edge.Caller.Func] = true
				queue = append(queue, edge.Caller)
			}
		}
	}
	// Close open callback inputs and repository dispatch over incoming edges.
	// This fixed point also handles recursive cycles with open inputs.
	for fn, node := range graph.Nodes {
		if fn == nil {
			continue
		}
		repository := !dependency(fn)
		callbacks := false
		if !repository {
			for _, parameter := range fn.Params {
				callbacks = callbacks || mapTypeCarriesCallback(parameter.Type(), map[types.Type]bool{})
			}
			for _, capture := range fn.FreeVars {
				callbacks = callbacks || mapTypeCarriesCallback(capture.Type(), map[types.Type]bool{})
			}
			if !callbacks {
				continue
			}
		}
		open := repository && len(fn.Blocks) == 0
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				site, call := instruction.(ssa.CallInstruction)
				if !call || site.Common().StaticCallee() != nil {
					continue
				}
				if _, builtin := site.Common().Value.(*ssa.Builtin); !builtin &&
					(!site.Common().IsInvoke() || repository && len(resolver.candidates(site)) == 0) {
					open = true
				}
			}
		}
		if open {
			resolver.open[fn] = true
			queue = append(queue, node)
		}
	}
	for len(queue) > 0 {
		node := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, edge := range node.In {
			if !resolver.open[edge.Caller.Func] {
				resolver.open[edge.Caller.Func] = true
				queue = append(queue, edge.Caller)
			}
		}
	}
	return resolver
}

// These runtime contracts supply the Go call edges hidden by runtime ABIs:
// time/sleep.go:173-182 registers f and goFunc invokes it; runtime/mcleanup.go:
// 17-18,76 specifies cleanup(arg), with cleanup at argument 1 and arg at 2.
func mapRuntimeCallback(fn *ssa.Function) int {
	if origin := fn.Origin(); origin != nil {
		fn = origin
	}
	if fn.Pkg != nil && ((fn.Pkg.Pkg.Path() == "time" && fn.Name() == "AfterFunc") ||
		(fn.Pkg.Pkg.Path() == "runtime" && fn.Name() == "AddCleanup")) {
		return 1
	}
	return -1
}

func (resolver *mapDependencyInvocations) resetQuery() {
	clear(resolver.frames)
	clear(resolver.arguments)
	clear(resolver.boxed)
	clear(resolver.projected)
	clear(resolver.zeroes)
}

func (resolver *mapDependencyInvocations) resetPass() {
	clear(resolver.blocks)
	clear(resolver.boxedRead)
	clear(resolver.effects)
	clear(resolver.writes)
	clear(resolver.calls)
	clear(resolver.bodies)
	clear(resolver.produced)
	clear(resolver.nilnesses)
	clear(resolver.returning)
	clear(resolver.loading)
	clear(resolver.storing)
	clear(resolver.following)
	clear(resolver.blockBusy)
	clear(resolver.active)
	clear(resolver.reported)
	resolver.collecting = nil
	resolver.producing = 0
	resolver.clock = 0
	resolver.low = int(^uint(0) >> 1)
	resolver.pass++
	resolver.grown = false
}

// Keep frame identities, origins and exact boxed types across passes. A pass
// that reads a set before it grows cannot certify any of its memoized proofs.
// Each retry adds a distinct origin or type to the finite frame/value space;
// only the final pass publishes calls, bodies, blocks, effects and failures.
func (resolver *mapDependencyInvocations) settle(run func()) {
	resolver.resetQuery()
	failures := len(resolver.failures)
	for {
		resolver.resetPass()
		resolver.failures = resolver.failures[:failures]
		run()
		if !resolver.grown {
			return
		}
	}
}

func (resolver *mapDependencyInvocations) invoked(site ssa.CallInstruction) []*ssa.Function {
	var found []*ssa.Function
	resolver.settle(func() {
		found = nil
		resolver.walk(site, site, nil, &found)
	})
	return found
}

func (resolver *mapDependencyInvocations) absorb(root ssa.CallInstruction, result *mapInvocationResult) {
	resolver.writes[root] = resolver.writes[root] || result.writes
	for _, current := range resolver.collecting {
		current.writes = current.writes || result.writes
		current.residual = current.residual || result.residual
		current.complete = current.complete && result.complete && result.done
		for _, target := range result.invoked {
			if !slices.Contains(current.invoked, target) {
				current.invoked = append(current.invoked, target)
			}
		}
	}
}

func (resolver *mapDependencyInvocations) write(root ssa.CallInstruction) {
	resolver.writes[root] = true
	for _, result := range resolver.collecting {
		result.writes = true
	}
}

func (resolver *mapDependencyInvocations) walk(root, site ssa.CallInstruction, caller *mapInvocationFrame, found *[]*ssa.Function) {
	key := mapInvocationCall{site, caller}
	if prior := resolver.calls[key]; prior != nil {
		resolver.absorb(root, prior)
		return
	}
	result := &mapInvocationResult{complete: true}
	resolver.calls[key] = result
	resolver.collecting = append(resolver.collecting, result)
	defer func() {
		result.done = true
		last := len(resolver.collecting) - 1
		resolver.collecting[last] = nil
		resolver.collecting = resolver.collecting[:last]
	}()
	targets, complete := resolver.targets(root, site, caller)
	if !complete {
		resolver.unresolved(root, site, "incomplete called value")
	}
	for _, target := range targets {
		if resolver.writer(target.function) {
			resolver.write(root)
			continue
		}
		if site.Common().StaticCallee() == nil || target.function.Parent() != nil || resolver.dependency(site.Parent()) {
			if !resolver.dependency(target.function) && !slices.Contains(*found, target.function) {
				*found = append(*found, target.function)
			}
		}
		resolver.walkTarget(root, site, target, found)
	}
}

func (resolver *mapDependencyInvocations) walkTarget(root, site ssa.CallInstruction, target mapInvocationTarget, found *[]*ssa.Function) {
	if prior := resolver.bodies[target]; prior != nil {
		resolver.absorb(root, prior)
		return
	}
	result := &mapInvocationResult{complete: true}
	resolver.bodies[target] = result
	resolver.collecting = append(resolver.collecting, result)
	defer func() {
		result.done = true
		last := len(resolver.collecting) - 1
		resolver.collecting[last] = nil
		resolver.collecting = resolver.collecting[:last]
	}()
	if !resolver.dependency(target.function) && mapFunctionSyntax(target.function) != nil {
		for _, current := range resolver.collecting {
			if !slices.Contains(current.invoked, target) {
				current.invoked = append(current.invoked, target)
			}
		}
	}
	fn := target.function
	if !resolver.relevant[fn] && !resolver.open[fn] && mapRuntimeCallback(fn) < 0 {
		return // No writer or open runtime handoff in the closed effect graph.
	}
	for prior := range resolver.active {
		if prior.function != fn {
			continue
		}
		if prior.frame.closure == target.frame.closure && prior.frame.outer == target.frame.outer &&
			prior.frame.unknownOuter == target.frame.unknownOuter &&
			slices.Equal(prior.frame.args, target.frame.args) {
			for _, current := range resolver.collecting {
				current.complete = false
			}
			return // The same function and bound inputs close this recursive edge.
		}
		resolver.unresolved(root, site, "recursive invocation with changing bindings")
		return
	}
	if at := mapRuntimeCallback(fn); at >= 0 {
		if at >= len(target.frame.args) {
			resolver.unresolved(root, site, "missing runtime callback argument")
			return
		}
		resolver.runtimeValue(root, site, target, at, found)
		return
	}
	if len(fn.Blocks) == 0 {
		resolver.unresolved(root, site, "missing graph-relevant function body")
		return
	}
	resolver.active[target] = true
	defer delete(resolver.active, target)
	reachable := resolver.reachable(root, target.frame)
	for _, block := range fn.Blocks {
		if !reachable[block] {
			continue
		}
		for _, instruction := range block.Instrs {
			if inner, ok := instruction.(ssa.CallInstruction); ok && !resolver.closedNonwriter(inner) {
				resolver.walk(root, inner, target.frame, found)
			}
		}
	}
}

func (resolver *mapDependencyInvocations) mayReach(site ssa.CallInstruction) bool {
	if resolver.runtimeSites[site] {
		return true
	}
	for _, fn := range resolver.candidates(site) {
		if resolver.relevant[fn] {
			return true
		}
	}
	return false
}

// An empty VTA edge set is not proof about an arbitrary called value. For an
// interface call, exclude graph effects only after checking the entire receiver
// contract against graph-relevant methods and repository methods with open calls.
func (resolver *mapDependencyInvocations) closedNonwriter(site ssa.CallInstruction) bool {
	if quiet, checked := resolver.nonwriters[site]; checked {
		return quiet
	}
	quiet := resolver.proveNonwriter(site)
	resolver.nonwriters[site] = quiet
	return quiet
}

func (resolver *mapDependencyInvocations) proveNonwriter(site ssa.CallInstruction) bool {
	if resolver.mayReach(site) {
		return false
	}
	common := site.Common()
	if fn := common.StaticCallee(); fn != nil {
		return !resolver.open[fn]
	}
	if _, builtin := common.Value.(*ssa.Builtin); builtin {
		return true
	}
	if !common.IsInvoke() {
		return false
	}
	for _, argument := range common.Args {
		if resolver.callbackInput(site, argument, map[ssa.Value]bool{}) {
			return false
		}
	}
	contract, ok := types.Unalias(common.Value.Type()).Underlying().(*types.Interface)
	if !ok {
		return false
	}
	key := mapInvocationMethod{contract, common.Method.Origin()}
	if quiet, checked := resolver.contracts[key]; checked {
		return quiet
	}
	quiet := true
	for _, receiver := range resolver.receivers {
		if types.IsInterface(receiver) || !types.Implements(receiver, contract) {
			continue
		}
		// The selected declaration can belong to an embedded base whose own
		// method set does not implement the full interface.
		selection := site.Parent().Prog.MethodSets.MethodSet(receiver).Lookup(common.Method.Pkg(), common.Method.Name())
		if selection == nil {
			quiet = false
			break
		}
		method := selection.Obj().(*types.Func).Origin()
		implementations := resolver.methods[method]
		if len(implementations) == 0 && resolver.packages[method.Pkg()] {
			quiet = false
			break
		}
		for _, implementation := range implementations {
			if resolver.relevant[implementation] || resolver.open[implementation] {
				quiet = false
				break
			}
		}
		if !quiet {
			break
		}
	}
	resolver.contracts[key] = quiet
	return quiet
}

// Variadic interface arguments can carry callbacks too. Inspect the compiler's
// argument array without treating the consuming call itself as an escape.
func (resolver *mapDependencyInvocations) callbackInput(consumer ssa.CallInstruction, value ssa.Value, active map[ssa.Value]bool) bool {
	if literal, ok := value.(*ssa.Const); ok && literal.IsNil() {
		return false
	}
	if active[value] {
		return true
	}
	active[value] = true
	defer delete(active, value)
	switch value := value.(type) {
	case *ssa.MakeInterface:
		return resolver.callbackInput(consumer, value.X, active)
	case *ssa.ChangeInterface:
		return resolver.callbackInput(consumer, value.X, active)
	case *ssa.ChangeType:
		return resolver.callbackInput(consumer, value.X, active)
	case *ssa.Slice:
		return resolver.callbackInput(consumer, value.X, active)
	case *ssa.Alloc:
		if _, array := mapDereference(value.Type()).Underlying().(*types.Array); array {
			for _, use := range resolver.referrers(value) {
				switch use := use.(type) {
				case *ssa.DebugRef:
				case *ssa.IndexAddr:
					for _, element := range resolver.referrers(use) {
						switch element := element.(type) {
						case *ssa.DebugRef, *ssa.UnOp:
						case *ssa.Store:
							if element.Addr != use || resolver.callbackInput(consumer, element.Val, active) {
								return true
							}
						default:
							return true
						}
					}
				case *ssa.Slice:
					for _, alias := range resolver.referrers(use) {
						if _, debug := alias.(*ssa.DebugRef); !debug && alias != consumer {
							return true
						}
					}
				default:
					return true
				}
			}
			return false
		}
	}
	if contract, ok := types.Unalias(value.Type()).Underlying().(*types.Interface); ok && contract.NumMethods() != 0 {
		for _, receiver := range resolver.receivers {
			if _, callable := mapDereference(receiver).Underlying().(*types.Signature); callable && types.Implements(receiver, contract) {
				return true
			}
		}
	}
	return mapTypeCarriesCallback(value.Type(), map[types.Type]bool{})
}

func mapTypeCarriesCallback(typ types.Type, active map[types.Type]bool) bool {
	typ = types.Unalias(typ)
	if active[typ] {
		return false
	}
	active[typ] = true
	defer delete(active, typ)
	switch typ := typ.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Interface:
		return typ.NumMethods() == 0
	case *types.Pointer:
		return mapTypeCarriesCallback(typ.Elem(), active)
	case *types.Slice:
		return mapTypeCarriesCallback(typ.Elem(), active)
	case *types.Array:
		return mapTypeCarriesCallback(typ.Elem(), active)
	case *types.Chan:
		return mapTypeCarriesCallback(typ.Elem(), active)
	case *types.Map:
		return mapTypeCarriesCallback(typ.Key(), active) || mapTypeCarriesCallback(typ.Elem(), active)
	case *types.Struct:
		for at := range typ.NumFields() {
			if mapTypeCarriesCallback(typ.Field(at).Type(), active) {
				return true
			}
		}
	}
	return false
}

func (resolver *mapDependencyInvocations) candidates(site ssa.CallInstruction) []*ssa.Function {
	if fn := site.Common().StaticCallee(); fn != nil {
		return []*ssa.Function{fn}
	}
	// A caller's VTA edges are indexed by site once, in edge order.
	parent := site.Parent()
	sites, indexed := resolver.callees[parent]
	if !indexed {
		sites = map[ssa.CallInstruction][]*ssa.Function{}
		if node := resolver.graph.Nodes[parent]; node != nil {
			for _, edge := range node.Out {
				if edge.Site != nil && !slices.Contains(sites[edge.Site], edge.Callee.Func) {
					sites[edge.Site] = append(sites[edge.Site], edge.Callee.Func)
				}
			}
		}
		resolver.callees[parent] = sites
	}
	return sites[site]
}

func (resolver *mapDependencyInvocations) targets(root, site ssa.CallInstruction, caller *mapInvocationFrame) ([]mapInvocationTarget, bool) {
	common := site.Common()
	if fn, ok := common.Value.(*ssa.Function); ok && !common.IsInvoke() {
		return []mapInvocationTarget{{fn, resolver.bind(site, caller, fn, nil, nil)}}, true
	}
	values, complete := resolver.values(root, mapInvocationValue{common.Value, caller}, map[mapInvocationValue]int{})
	var found []mapInvocationTarget
	for _, value := range values {
		if projection, ok := resolver.projection(root, value, map[mapInvocationValue]bool{}); ok {
			if common.IsInvoke() {
				projection.method = common.Method.Name()
			}
			projection.bindArguments = common.IsInvoke() || len(common.Args) > 0
			resolver.addEffect(root, projection)
			continue
		}
		if common.IsInvoke() {
			matched := false
			for _, fn := range resolver.candidates(site) {
				receiver := fn.Signature.Recv()
				if receiver != nil && resolver.receiverMatches(value, receiver.Type()) {
					matched = true
					target := mapInvocationTarget{fn, resolver.bindReceiver(site, caller, fn, value)}
					if !slices.Contains(found, target) {
						found = append(found, target)
					}
				}
			}
			complete = complete && matched
		} else if fn, closure := mapCallable(value); fn != nil {
			target := mapInvocationTarget{fn, resolver.bind(site, caller, fn, closure, value.frame)}
			if !slices.Contains(found, target) {
				found = append(found, target)
			}
		} else if !mapNilCallback(value.value) {
			complete = false
		}
	}
	// There is deliberately no VTA-union fallback for an unresolved argument.
	return found, complete
}

func mapCallable(value mapInvocationValue) (*ssa.Function, *ssa.MakeClosure) {
	switch v := value.value.(type) {
	case *ssa.Function:
		return v, nil
	case *ssa.MakeClosure:
		fn, _ := v.Fn.(*ssa.Function)
		return fn, v
	}
	return nil, nil
}

func mapNilCallback(value ssa.Value) bool {
	literal, ok := value.(*ssa.Const)
	if !ok || !literal.IsNil() {
		return false
	}
	switch types.Unalias(literal.Type()).Underlying().(type) {
	case *types.Signature, *types.Interface, *types.Pointer, *types.Map, *types.Slice, *types.Chan:
		return true
	}
	return false // A zero struct Const is not a nil interface or function.
}

func (resolver *mapDependencyInvocations) bind(site ssa.CallInstruction, caller *mapInvocationFrame, fn *ssa.Function, closure *ssa.MakeClosure, outer *mapInvocationFrame) *mapInvocationFrame {
	var arguments []mapInvocationValue
	if site.Common().IsInvoke() {
		arguments = append(arguments, mapInvocationValue{site.Common().Value, caller})
	}
	for _, argument := range site.Common().Args {
		arguments = append(arguments, mapInvocationValue{argument, caller})
	}
	return resolver.boundFrame(site, caller, fn, closure, outer, arguments)
}

func (resolver *mapDependencyInvocations) bindReceiver(site ssa.CallInstruction, caller *mapInvocationFrame, fn *ssa.Function, receiver mapInvocationValue) *mapInvocationFrame {
	arguments := []mapInvocationValue{receiver}
	for _, argument := range site.Common().Args {
		arguments = append(arguments, mapInvocationValue{argument, caller})
	}
	return resolver.boundFrame(site, caller, fn, nil, nil, arguments)
}

func (resolver *mapDependencyInvocations) boundFrame(site ssa.CallInstruction, caller *mapInvocationFrame, fn *ssa.Function, closure *ssa.MakeClosure, outer *mapInvocationFrame, arguments []mapInvocationValue) *mapInvocationFrame {
	outer, unknownOuter := mapInvocationOuter(fn, closure, outer)
	var identity *mapInvocationArgs
	for at := len(arguments) - 1; at >= 0; at-- {
		arguments[at] = resolver.frameArgument(fn, arguments[at])
		key := mapInvocationArgKey{arguments[at], identity}
		if prior := resolver.arguments[key]; prior != nil {
			identity = prior
		} else {
			identity = &mapInvocationArgs{arguments[at], identity}
			resolver.arguments[key] = identity
		}
	}
	key := mapInvocationKey{site: site, callee: fn, closure: closure, outer: outer, arguments: identity, unknownOuter: unknownOuter}
	if frame := resolver.frames[key]; frame != nil {
		if frame.addOrigin(mapInvocationOrigin{site, caller}) {
			resolver.grown = resolver.grown || frame.originsRead == resolver.pass
		}
		return frame
	}
	frame := &mapInvocationFrame{
		function: fn, args: arguments, closure: closure, outer: outer, unknownOuter: unknownOuter,
		within: mapInvocationWithin(fn, arguments, outer),
	}
	frame.addOrigin(mapInvocationOrigin{site, caller})
	resolver.frames[key] = frame
	return frame
}

// Keep discovery order in origins. The index is only a lookup aid; the short
// prefix avoids a map allocation for frames with at most eight origins.
func (frame *mapInvocationFrame) addOrigin(origin mapInvocationOrigin) bool {
	if frame.originSet != nil {
		if frame.originSet[origin] {
			return false
		}
	} else {
		if slices.Contains(frame.origins, origin) {
			return false
		}
		if len(frame.origins) >= 8 {
			frame.originSet = make(map[mapInvocationOrigin]bool, len(frame.origins)+1)
			for _, prior := range frame.origins {
				frame.originSet[prior] = true
			}
		}
	}
	frame.origins = append(frame.origins, origin)
	if frame.originSet != nil {
		frame.originSet[origin] = true
	}
	return true
}

// Frame ancestry is immutable and excludes discovery-order-dependent origins.
// Every argument link adds a function not already present in that argument.
func (resolver *mapDependencyInvocations) frameArgument(fn *ssa.Function, ref mapInvocationValue) mapInvocationValue {
	ref = resolver.canonical(ref, map[mapInvocationValue]bool{})
	if ref.frame != nil && slices.Contains(ref.frame.within, fn) {
		return mapInvocationValue{}
	}
	return ref
}

// A cut outer is not an unbound outer: its captures must stay unknown rather
// than borrowing the context-insensitive bindings used by ordinary nil frames.
func mapInvocationOuter(fn *ssa.Function, closure *ssa.MakeClosure, outer *mapInvocationFrame) (*mapInvocationFrame, bool) {
	if closure == nil && len(fn.FreeVars) == 0 {
		return nil, false
	}
	if outer != nil && slices.Contains(outer.within, fn) {
		return nil, true
	}
	return outer, false
}

func mapInvocationWithin(fn *ssa.Function, arguments []mapInvocationValue, outer *mapInvocationFrame) []*ssa.Function {
	within := []*ssa.Function{fn}
	include := func(frame *mapInvocationFrame) {
		if frame != nil {
			for _, enclosing := range frame.within {
				if !slices.Contains(within, enclosing) {
					within = append(within, enclosing)
				}
			}
		}
	}
	include(outer)
	for _, argument := range arguments {
		include(argument.frame)
	}
	return within
}

func (resolver *mapDependencyInvocations) canonical(ref mapInvocationValue, active map[mapInvocationValue]bool) mapInvocationValue {
	if ref.value == nil || active[ref] {
		return ref
	}
	active[ref] = true
	if bound, ok := ref.binding(); ok {
		return resolver.canonical(bound, active)
	}
	switch ref.value.(type) {
	case *ssa.Function, *ssa.Global, *ssa.Const:
		ref.frame = nil
	}
	return ref
}

func (value mapInvocationValue) binding() (mapInvocationValue, bool) {
	if value.frame == nil {
		return mapInvocationValue{}, false
	}
	frame := value.frame
	switch v := value.value.(type) {
	case *ssa.Parameter:
		for at, parameter := range frame.function.Params {
			if parameter == v && at < len(frame.args) {
				return frame.args[at], true
			}
		}
	case *ssa.FreeVar:
		if frame.unknownOuter {
			return mapInvocationValue{}, true
		}
		if frame.closure != nil {
			for at, variable := range frame.function.FreeVars {
				if variable == v && at < len(frame.closure.Bindings) {
					return mapInvocationValue{frame.closure.Bindings[at], frame.outer}, true
				}
			}
		}
	}
	return mapInvocationValue{}, false
}

func (resolver *mapDependencyInvocations) values(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	if ref.value == nil {
		return nil, false
	}
	if stamp := active[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	active[ref] = resolver.clock
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.values(root, bound, active)
	}
	if container := resolver.ranges[ref.value]; container != nil {
		return resolver.elements(root, mapInvocationValue{container, ref.frame}, active)
	}
	if _, ok := resolver.projection(root, ref, map[mapInvocationValue]bool{}); ok {
		return []mapInvocationValue{ref}, true
	}
	follow := func(value ssa.Value) ([]mapInvocationValue, bool) {
		return resolver.values(root, mapInvocationValue{value, ref.frame}, active)
	}
	switch value := ref.value.(type) {
	case *ssa.Function, *ssa.MakeClosure, *ssa.Const, *ssa.Alloc, *ssa.Global, *ssa.MakeMap:
		return []mapInvocationValue{ref}, true
	case *ssa.Parameter:
		// A parameter encountered through shared storage belongs to a producer,
		// not this root's formal inputs. Resolve its real incoming assignments.
		var found []mapInvocationValue
		complete := true
		node := resolver.graph.Nodes[value.Parent()]
		if node == nil || len(node.In) == 0 {
			return nil, false
		}
		for _, edge := range node.In {
			if edge.Site == nil {
				complete = false
				continue
			}
			frame := resolver.bind(edge.Site, nil, value.Parent(), nil, nil)
			values, ok := resolver.values(root, mapInvocationValue{value, frame}, active)
			found = append(found, values...)
			complete = complete && ok
		}
		return found, complete
	case *ssa.FreeVar:
		captures, complete := resolver.captures(ref)
		var found []mapInvocationValue
		for _, capture := range captures {
			values, ok := resolver.values(root, capture, active)
			found = append(found, values...)
			complete = complete && ok
		}
		return found, complete
	case *ssa.ChangeType:
		values, complete := follow(value.X)
		if _, named := types.Unalias(value.Type()).(*types.Named); named {
			for _, source := range values {
				resolver.box(source, value.Type())
			}
		}
		return values, complete
	case *ssa.Convert:
		return follow(value.X)
	case *ssa.MakeInterface:
		values, complete := follow(value.X)
		for _, source := range values {
			resolver.box(source, value.X.Type())
		}
		return values, complete
	case *ssa.ChangeInterface:
		return follow(value.X)
	case *ssa.TypeAssert:
		if !value.CommaOk {
			return resolver.asserted(root, mapInvocationValue{value.X, ref.frame}, value.AssertedType, active)
		}
	case *ssa.Phi:
		var found []mapInvocationValue
		complete := true
		for _, edge := range value.Edges {
			values, ok := follow(edge)
			found = append(found, values...)
			complete = complete && ok
		}
		return found, complete
	case *ssa.Call:
		return resolver.result(root, value, ref.frame, 0, active)
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			return resolver.result(root, call, ref.frame, value.Index, active)
		}
		if asserted, ok := value.Tuple.(*ssa.TypeAssert); ok && value.Index == 0 {
			return resolver.asserted(root, mapInvocationValue{asserted.X, ref.frame}, asserted.AssertedType, active)
		}
		if lookup, ok := value.Tuple.(*ssa.Lookup); ok && value.Index == 0 {
			return resolver.mapValues(root, mapInvocationValue{lookup.X, ref.frame}, lookup.Index, active)
		}
		if next, ok := value.Tuple.(*ssa.Next); ok {
			if iterator, ok := next.Iter.(*ssa.Range); ok && !next.IsString {
				values, complete := resolver.mapContents(root, mapInvocationValue{iterator.X, ref.frame}, nil, value.Index == 1, active)
				if value.Index == 0 {
					if complete && len(values) == 0 {
						return []mapInvocationValue{{resolver.falseValue, nil}}, true
					}
					return nil, false
				}
				return values, complete
			}
		}
	case *ssa.Field:
		return resolver.selected(root, mapInvocationValue{value.X, ref.frame}, []int{value.Field}, active)
	case *ssa.Lookup:
		return resolver.mapValues(root, mapInvocationValue{value.X, ref.frame}, value.Index, active)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			if _, indexed := value.X.(*ssa.IndexAddr); indexed {
				return nil, false
			}
			if _, aggregate := types.Unalias(value.Type()).Underlying().(*types.Struct); aggregate {
				return []mapInvocationValue{ref}, true
			}
			return resolver.loaded(root, mapInvocationValue{value.X, ref.frame}, nil, active)
		}
	}
	return nil, false
}

func (resolver *mapDependencyInvocations) result(root, site ssa.CallInstruction, caller *mapInvocationFrame, index int, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	key := mapInvocationReturn{mapInvocationCall{site, caller}, index}
	if prior := resolver.produced[key]; prior != nil {
		return prior.values, prior.complete
	}
	resolver.clock++
	stamp, saved := resolver.clock, resolver.low
	resolver.low = int(^uint(0) >> 1)
	var found []mapInvocationValue
	complete := true
	known := resolver.visitReturnSources(root, site, caller, index, nil, func(source mapInvocationValue) bool {
		values, ok := resolver.values(root, source, active)
		for _, value := range values {
			if !slices.Contains(found, value) {
				found = append(found, value)
			}
		}
		complete = complete && ok
		return true
	})
	complete = complete && known
	// Older cuts and mutable origins make this result provisional. A stable
	// incomplete result is reusable, including one that closes its own cycle.
	if resolver.low >= stamp {
		found = slices.Clip(found)
		resolver.produced[key] = &mapInvocationProduced{values: found, complete: complete}
	}
	resolver.low = min(saved, resolver.low)
	return found, complete
}

// visitReturnSources visits the source each target of site returns at index,
// in target and Return order, while visit reports that the visit goes on. A
// source that late names waits until every other source has been visited, so
// a visit that stops early meets the cheap sources first. A stopped visit has
// not accounted for every source, so it reports an incomplete set.
func (resolver *mapDependencyInvocations) visitReturnSources(root, site ssa.CallInstruction, caller *mapInvocationFrame, index int, late func(ssa.Value) bool, visit func(mapInvocationValue) bool) bool {
	if stamp := resolver.returning[site]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return false
	}
	resolver.clock++
	resolver.returning[site] = resolver.clock
	defer delete(resolver.returning, site)
	// Producer lookup does not attribute invocation to its later consumer.
	before := resolver.effects[root]
	defer func() { resolver.effects[root] = before }()
	resolver.producing++
	defer func() { resolver.producing-- }()
	targets, complete := resolver.targets(root, site, caller)
	if len(targets) == 0 {
		return false // A deferred invocation does not prove its returned value.
	}
	for _, target := range targets {
		complete = complete && slices.ContainsFunc(resolver.returnsOf(target.function), func(returned *ssa.Return) bool {
			return index < len(returned.Results)
		})
	}
	for _, deferred := range []bool{false, true} {
		if deferred && late == nil {
			break
		}
		for _, target := range targets {
			for _, returned := range resolver.returnsOf(target.function) {
				if index >= len(returned.Results) {
					continue
				}
				source := returned.Results[index]
				if late != nil && late(source) != deferred {
					continue
				}
				if !visit(mapInvocationValue{source, target.frame}) {
					return false
				}
			}
		}
	}
	return complete
}

// returnsOf lists fn's Return instructions in block and instruction order,
// read from its body once.
func (resolver *mapDependencyInvocations) returnsOf(fn *ssa.Function) []*ssa.Return {
	returns, read := resolver.returns[fn]
	if !read {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if returned, ok := instruction.(*ssa.Return); ok {
					returns = append(returns, returned)
				}
			}
		}
		resolver.returns[fn] = returns
	}
	return returns
}

func (resolver *mapDependencyInvocations) selected(root ssa.CallInstruction, ref mapInvocationValue, path []int, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	if len(path) == 0 {
		return resolver.values(root, ref, active)
	}
	if ref.value == nil {
		return nil, false
	}
	if stamp := active[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	active[ref] = resolver.clock
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.selected(root, bound, path, active)
	}
	if projection, ok := resolver.projection(root, ref, map[mapInvocationValue]bool{}); ok {
		typ := ref.value.Type()
		for _, at := range path {
			structure, ok := mapDereference(typ).Underlying().(*types.Struct)
			if !ok || at >= structure.NumFields() {
				return nil, false
			}
			projection.fields = append(projection.fields, structure.Field(at).Name())
			typ = structure.Field(at).Type()
		}
		if _, callback := types.Unalias(typ).Underlying().(*types.Signature); !callback {
			return nil, false
		}
		return []mapInvocationValue{resolver.projectedValue(ref, projection)}, true
	}
	switch value := ref.value.(type) {
	case *ssa.Alloc, *ssa.Global:
		return resolver.loaded(root, ref, path, active)
	case *ssa.FreeVar:
		captures, complete := resolver.captures(ref)
		var found []mapInvocationValue
		for _, source := range captures {
			values, ok := resolver.selected(root, source, path, active)
			found = append(found, values...)
			complete = complete && ok
		}
		return found, complete
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return resolver.loaded(root, mapInvocationValue{value.X, ref.frame}, path, active)
		}
	case *ssa.Field:
		return resolver.selected(root, mapInvocationValue{value.X, ref.frame}, append([]int{value.Field}, path...), active)
	case *ssa.Phi:
		var found []mapInvocationValue
		complete := true
		for _, edge := range value.Edges {
			values, ok := resolver.selected(root, mapInvocationValue{edge, ref.frame}, path, active)
			found = append(found, values...)
			complete = complete && ok
		}
		return found, complete
	case *ssa.Call:
		var found []mapInvocationValue
		complete := true
		known := resolver.visitReturnSources(root, value, ref.frame, 0, nil, func(source mapInvocationValue) bool {
			values, ok := resolver.selected(root, source, path, active)
			found = append(found, values...)
			complete = complete && ok
			return true
		})
		return found, complete && known
	case *ssa.ChangeType:
		return resolver.selected(root, mapInvocationValue{value.X, ref.frame}, path, active)
	case *ssa.TypeAssert, *ssa.Extract:
		values, complete := resolver.values(root, ref, map[mapInvocationValue]int{})
		var found []mapInvocationValue
		for _, source := range values {
			selected, known := resolver.selected(root, source, path, active)
			found = append(found, selected...)
			complete = complete && known
		}
		return found, complete
	case *ssa.Const:
		if value.IsNil() {
			typ := value.Type()
			for _, at := range path {
				structure, ok := types.Unalias(typ).Underlying().(*types.Struct)
				if !ok || at >= structure.NumFields() {
					return nil, false
				}
				typ = structure.Field(at).Type()
			}
			return []mapInvocationValue{{resolver.zero(typ), ref.frame}}, true
		}
	}
	return nil, false
}

func (resolver *mapDependencyInvocations) loaded(root ssa.CallInstruction, address mapInvocationValue, path []int, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	stored, complete := resolver.memory(root, address, path)
	var found []mapInvocationValue
	for _, source := range stored {
		values, ok := resolver.values(root, source, active)
		found = append(found, values...)
		complete = complete && ok
	}
	return found, complete
}

func (resolver *mapDependencyInvocations) memory(root ssa.CallInstruction, ref mapInvocationValue, path []int) ([]mapInvocationValue, bool) {
	if ref.value == nil {
		return nil, false
	}
	if stamp := resolver.loading[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	resolver.loading[ref] = resolver.clock
	defer delete(resolver.loading, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.memory(root, bound, path)
	}
	if field, ok := ref.value.(*ssa.FieldAddr); ok {
		return resolver.memory(root, mapInvocationValue{field.X, ref.frame}, append([]int{field.Field}, path...))
	}
	if _, allocation := ref.value.(*ssa.Alloc); !allocation {
		if _, global := ref.value.(*ssa.Global); !global {
			values, complete := resolver.values(root, ref, map[mapInvocationValue]int{})
			var found []mapInvocationValue
			for _, value := range values {
				if value == ref {
					complete = false
					continue
				}
				stored, ok := resolver.memory(root, value, path)
				found = append(found, stored...)
				complete = complete && ok
			}
			return found, complete
		}
	}
	return resolver.stores(root, ref, path)
}

func (resolver *mapDependencyInvocations) referrers(value ssa.Value) []ssa.Instruction {
	if global, ok := value.(*ssa.Global); ok {
		return resolver.globals[global]
	}
	if value.Referrers() != nil {
		return *value.Referrers()
	}
	return nil
}

// Synthesized leaves keep their identity while a query's passes converge, just
// like SSA values and projected leaves. Fresh leaves would make their frames
// and boxed-type sets grow again on every pass.
func (resolver *mapDependencyInvocations) zero(typ types.Type) *ssa.Const {
	if prior := resolver.zeroes[typ]; prior != nil {
		return prior
	}
	value := ssa.NewConst(nil, typ)
	resolver.zeroes[typ] = value
	return value
}

func (resolver *mapDependencyInvocations) stores(root ssa.CallInstruction, address mapInvocationValue, path []int) ([]mapInvocationValue, bool) {
	if stamp := resolver.storing[address]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	resolver.storing[address] = resolver.clock
	defer delete(resolver.storing, address)
	var found []mapInvocationValue
	complete := true
	alias := func(value ssa.Value, frame *mapInvocationFrame, selected []int) {
		values, ok := resolver.stores(root, mapInvocationValue{value, frame}, selected)
		found = append(found, values...)
		complete = complete && ok
	}
	for _, use := range resolver.referrers(address.value) {
		if address.frame != nil && use.Parent() == address.frame.function && !resolver.reachable(root, address.frame)[use.Block()] {
			continue
		}
		// A global's referrers lie in any function. A referrer outside the
		// address's own function is read with no frame, never one borrowed
		// from another function, whose captures would supply a wrong context.
		useFrame := address.frame
		if useFrame != nil && useFrame.function != use.Parent() {
			useFrame = nil
		}
		switch use := use.(type) {
		case *ssa.DebugRef:
		case *ssa.UnOp:
			complete = complete && use.Op == token.MUL && use.X == address.value
		case *ssa.Field:
			// A field read from an aggregate value is not a store through its
			// address. Follow a selected pointer component only if the remaining
			// path continues into that component.
			if len(path) > 1 && use.Field == path[0] {
				alias(use, useFrame, path[1:])
			}
		case *ssa.FieldAddr:
			if len(path) == 0 {
				complete = false
			} else if use.Field == path[0] {
				alias(use, useFrame, path[1:])
			}
		case *ssa.IndexAddr:
			// A -1 path component selects every array element.
			if len(path) == 0 || path[0] != -1 {
				complete = false
				continue
			}
			alias(use, useFrame, path[1:])
		case *ssa.Slice:
			alias(use, useFrame, path)
		case *ssa.Store:
			if use.Addr != address.value {
				complete = false
				continue
			}
			if len(path) > 0 {
				values, ok := resolver.selected(root, mapInvocationValue{use.Val, useFrame}, path, map[mapInvocationValue]int{})
				found = append(found, values...)
				complete = complete && ok
			} else {
				found = append(found, mapInvocationValue{use.Val, useFrame})
			}
		case *ssa.MakeClosure:
			fn := use.Fn.(*ssa.Function)
			frame := resolver.captureFrame(use, useFrame)
			matched := false
			for at, binding := range use.Bindings {
				if binding == address.value && at < len(fn.FreeVars) {
					matched = true
					alias(fn.FreeVars[at], frame, path)
				}
			}
			complete = complete && matched
		case *ssa.ChangeType:
			alias(use, useFrame, path)
		case *ssa.Convert:
			alias(use, useFrame, path)
		case *ssa.MakeInterface:
			alias(use, useFrame, path)
		case ssa.CallInstruction:
			if builtin, ok := use.Common().Value.(*ssa.Builtin); ok {
				switch builtin.Name() {
				case "len", "cap", "delete", "close", "print", "println", "panic", "recover":
					continue // These operations do not mutate their pointer-valued key/argument.
				case "append":
					if len(use.Common().Args) > 0 && use.Common().Args[0] == address.value {
						alias(use.Value(), useFrame, path)
					}
					continue
				}
			}
			before := resolver.effects[root]
			resolver.producing++
			targets, known := resolver.targets(root, use, useFrame)
			resolver.producing--
			resolver.effects[root] = before
			complete = complete && known
			matched := false
			for _, target := range targets {
				if len(target.function.Blocks) == 0 {
					complete = false
				}
				for at, parameter := range target.function.Params {
					if mapInvocationArgument(use, at) == address.value {
						matched = true
						alias(parameter, target.frame, path)
					}
				}
			}
			complete = complete && matched
		case *ssa.Phi:
			alias(use, useFrame, path)
		case *ssa.Return:
			if address.frame == nil || address.frame.function != use.Parent() {
				complete = false
				continue
			}
			for at, returned := range use.Results {
				if returned != address.value {
					continue
				}
				aliases, known := resolver.returnAliases(root, address.frame, at)
				complete = complete && known
				for _, returned := range aliases {
					alias(returned.value, returned.frame, path)
				}
			}
		default:
			complete = false
		}
	}
	return found, complete
}

// A capture frame is a view of a closure's cells, not one invocation of its
// body. Follow the closure value to its actual calls before aliasing a returned
// cell into their results; the view itself has no invocation origins.
func (resolver *mapDependencyInvocations) returnAliases(root ssa.CallInstruction, frame *mapInvocationFrame, index int) ([]mapInvocationValue, bool) {
	if frame == nil {
		return nil, false
	}
	resolver.low = 0 // Return aliases depend on origins discovered later.
	var origins []mapInvocationOrigin
	var complete bool
	if frame.capture {
		if frame.unknownOuter {
			return nil, false
		}
		origins, complete = resolver.closureCalls(root, mapInvocationValue{frame.closure, frame.outer})
	} else {
		frame.originsRead = resolver.pass
		origins, complete = frame.origins, len(frame.origins) != 0
	}
	var found []mapInvocationValue
	for _, origin := range origins {
		value := origin.site.Value()
		if value == nil {
			continue // A go/defer caller cannot read this return value.
		}
		if frame.function.Signature.Results().Len() == 1 {
			found = append(found, mapInvocationValue{value, origin.caller})
		} else {
			for _, read := range resolver.referrers(value) {
				if extract, ok := read.(*ssa.Extract); ok && extract.Index == index {
					found = append(found, mapInvocationValue{extract, origin.caller})
				}
			}
		}
	}
	return found, complete
}

// Follow a particular closure value forward in its bound context. Unsupported
// escapes leave the caller set open; they never borrow other VTA callers'
// captures. The local worklist closes flow cycles, while following guards
// recursive caller questions reached through return aliases and storage.
func (resolver *mapDependencyInvocations) closureCalls(root ssa.CallInstruction, ref mapInvocationValue) ([]mapInvocationOrigin, bool) {
	if stamp := resolver.following[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	resolver.following[ref] = resolver.clock
	defer delete(resolver.following, ref)
	seen := map[mapInvocationValue]bool{}
	pending := []mapInvocationValue{ref}
	var found []mapInvocationOrigin
	complete := true
	for len(pending) != 0 {
		ref := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if ref.value == nil {
			complete = false
			continue
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if ref.frame != nil && ref.frame.capture {
			frame := ref.frame
			if frame.unknownOuter {
				complete = false
				continue
			}
			origins, known := resolver.closureCalls(root, mapInvocationValue{frame.closure, frame.outer})
			complete = complete && known
			for _, origin := range origins {
				invocation := resolver.bind(origin.site, origin.caller, frame.function, frame.closure, frame.outer)
				pending = append(pending, mapInvocationValue{ref.value, invocation})
			}
			continue
		}
		follow := func(value ssa.Value, frame *mapInvocationFrame) {
			pending = append(pending, mapInvocationValue{value, frame})
		}
		for _, use := range resolver.referrers(ref.value) {
			if ref.frame != nil && use.Parent() == ref.frame.function && !resolver.reachable(root, ref.frame)[use.Block()] {
				continue
			}
			useFrame := ref.frame
			if useFrame != nil && useFrame.function != use.Parent() {
				useFrame = nil
			}
			switch use := use.(type) {
			case *ssa.DebugRef, *ssa.BinOp:
			case *ssa.ChangeType:
				follow(use, useFrame)
			case *ssa.Convert:
				follow(use, useFrame)
			case *ssa.ChangeInterface:
				follow(use, useFrame)
			case *ssa.MakeInterface:
				follow(use, useFrame)
			case *ssa.Phi:
				follow(use, useFrame)
			case *ssa.TypeAssert:
				if !use.CommaOk {
					follow(use, useFrame)
				} else {
					for _, read := range resolver.referrers(use) {
						if extract, ok := read.(*ssa.Extract); ok && extract.Index == 0 {
							follow(extract, useFrame)
						}
					}
				}
			case *ssa.MakeClosure:
				fn := use.Fn.(*ssa.Function)
				frame := resolver.captureFrame(use, useFrame)
				for at, binding := range use.Bindings {
					if binding == ref.value && at < len(fn.FreeVars) {
						follow(fn.FreeVars[at], frame)
					}
				}
			case *ssa.Return:
				if useFrame == nil {
					complete = false
					continue
				}
				for at, returned := range use.Results {
					if returned == ref.value {
						aliases, known := resolver.returnAliases(root, useFrame, at)
						pending = append(pending, aliases...)
						complete = complete && known
					}
				}
			case ssa.CallInstruction:
				if !use.Common().IsInvoke() && use.Common().Value == ref.value {
					origin := mapInvocationOrigin{use, useFrame}
					if !slices.Contains(found, origin) {
						found = append(found, origin)
					}
				}
				passed := false
				for _, argument := range use.Common().Args {
					passed = passed || argument == ref.value
				}
				if use.Common().IsInvoke() {
					passed = passed || use.Common().Value == ref.value
				}
				if !passed {
					continue
				}
				before := resolver.effects[root]
				resolver.producing++
				targets, known := resolver.targets(root, use, useFrame)
				resolver.producing--
				resolver.effects[root] = before
				complete = complete && known
				matched := false
				for _, target := range targets {
					if len(target.function.Blocks) == 0 {
						complete = false
					}
					for at, parameter := range target.function.Params {
						if mapInvocationArgument(use, at) == ref.value {
							matched = true
							follow(parameter, target.frame)
						}
					}
				}
				complete = complete && matched
			default:
				complete = false
			}
		}
	}
	return found, complete
}

func (resolver *mapDependencyInvocations) mapValues(root ssa.CallInstruction, ref mapInvocationValue, key ssa.Value, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	return resolver.mapContents(root, ref, key, false, active)
}

func (resolver *mapDependencyInvocations) mapContents(root ssa.CallInstruction, ref mapInvocationValue, key ssa.Value, keys bool, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	if ref.value == nil {
		return nil, false
	}
	if stamp := active[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	active[ref] = resolver.clock
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.mapContents(root, bound, key, keys, active)
	}
	if allocation, ok := ref.value.(*ssa.MakeMap); ok {
		var found []mapInvocationValue
		complete := true
		for _, use := range resolver.referrers(allocation) {
			switch use := use.(type) {
			case *ssa.MapUpdate:
				if left, ok := key.(*ssa.Const); ok {
					if right, ok := use.Key.(*ssa.Const); ok && left.Value != nil && right.Value != nil &&
						!constant.Compare(left.Value, token.EQL, right.Value) {
						continue
					}
				}
				entry := use.Value
				if keys {
					entry = use.Key
				}
				values, ok := resolver.values(root, mapInvocationValue{entry, ref.frame}, active)
				found = append(found, values...)
				complete = complete && ok
			case *ssa.Lookup, *ssa.Range, *ssa.DebugRef:
			case *ssa.Return:
				// A caller can mutate a returned map through an alias. Until
				// those aliases are resolved, its literal is not a closed set.
				complete = false
			case *ssa.Store:
				if global, exported := use.Addr.(*ssa.Global); exported && use.Val == allocation {
					values, known := resolver.globalMapUses(root, global, key, keys, active)
					found = append(found, values...)
					complete = complete && known
				} else {
					complete = false
				}
			default:
				complete = false
			}
		}
		return found, complete
	}
	values, complete := resolver.values(root, ref, map[mapInvocationValue]int{})
	var found []mapInvocationValue
	for _, value := range values {
		if value == ref {
			if mapNilCallback(value.value) {
				continue
			}
			complete = false
			continue
		}
		entries, ok := resolver.mapContents(root, value, key, keys, active)
		found = append(found, entries...)
		complete = complete && ok
	}
	return found, complete
}

// Slice producers form a union of initial elements and later stores. Revisiting
// that same producer closes the union. Escapes still make stores incomplete.
func (resolver *mapDependencyInvocations) elements(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	if ref.value == nil {
		return nil, false
	}
	if stamp := active[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, true
	}
	resolver.clock++
	active[ref] = resolver.clock
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.elements(root, bound, active)
	}
	if projection, ok := resolver.projection(root, ref, map[mapInvocationValue]bool{}); ok {
		projection.elements = true
		return []mapInvocationValue{resolver.projectedValue(ref, projection)}, true
	}
	var sources []mapInvocationValue
	complete := true
	switch value := ref.value.(type) {
	case *ssa.Alloc:
		sources, complete = resolver.stores(root, ref, []int{-1})
		var found []mapInvocationValue
		for _, source := range sources {
			values, known := resolver.values(root, source, active)
			found = append(found, values...)
			complete = complete && known
		}
		return found, complete
	case *ssa.Slice:
		if value.Low != nil || value.High != nil || value.Max != nil {
			return nil, false
		}
		return resolver.elements(root, mapInvocationValue{value.X, ref.frame}, active)
	case *ssa.Phi:
		for _, edge := range value.Edges {
			sources = append(sources, mapInvocationValue{edge, ref.frame})
		}
	case *ssa.UnOp:
		if value.Op != token.MUL {
			return nil, false
		}
		sources, complete = resolver.memory(root, mapInvocationValue{value.X, ref.frame}, nil)
	case *ssa.Call:
		if builtin, ok := value.Common().Value.(*ssa.Builtin); ok && builtin.Name() == "append" {
			var found []mapInvocationValue
			for _, argument := range value.Common().Args {
				values, known := resolver.elements(root, mapInvocationValue{argument, ref.frame}, active)
				found = append(found, values...)
				complete = complete && known
			}
			return found, complete
		} else {
			sources, complete = resolver.result(root, value, ref.frame, 0, map[mapInvocationValue]int{})
		}
	case *ssa.Const:
		return nil, mapNilCallback(value)
	default:
		sources, complete = resolver.values(root, ref, map[mapInvocationValue]int{})
	}
	var found []mapInvocationValue
	for _, source := range sources {
		if source == ref {
			complete = false
			continue
		}
		values, known := resolver.elements(root, source, active)
		found = append(found, values...)
		complete = complete && known
	}
	return found, complete
}

func (resolver *mapDependencyInvocations) projectedValue(ref mapInvocationValue, projection mapInvocationProjection) mapInvocationValue {
	fields := strings.Join(projection.fields, ".")
	if projection.elements {
		fields += "[]"
	}
	key := mapProjectionKey{projection.position, fields}
	projected := resolver.projected[key]
	if projected == nil {
		projected = &mapProjectedValue{Value: ref.value, effect: projection}
		resolver.projected[key] = projected
	}
	return mapInvocationValue{projected, ref.frame}
}

func (resolver *mapDependencyInvocations) captures(ref mapInvocationValue) ([]mapInvocationValue, bool) {
	variable, ok := ref.value.(*ssa.FreeVar)
	if !ok {
		return nil, false
	}
	fn := variable.Parent()
	at := slices.Index(fn.FreeVars, variable)
	if at < 0 || fn.Referrers() == nil {
		return nil, false
	}
	var found []mapInvocationValue
	complete := true
	for _, use := range *fn.Referrers() {
		if _, debug := use.(*ssa.DebugRef); debug {
			continue
		}
		closure, ok := use.(*ssa.MakeClosure)
		if !ok || closure.Fn != fn || at >= len(closure.Bindings) {
			complete = false
			continue
		}
		outer := ref.frame
		for outer != nil && outer.function != closure.Parent() && !outer.unknownOuter {
			outer = outer.outer
		}
		if outer != nil && outer.function != closure.Parent() {
			complete = false
			continue
		}
		value := mapInvocationValue{closure.Bindings[at], outer}
		if !slices.Contains(found, value) {
			found = append(found, value)
		}
	}
	return found, complete && len(found) > 0
}

func (resolver *mapDependencyInvocations) captureFrame(closure *ssa.MakeClosure, outer *mapInvocationFrame) *mapInvocationFrame {
	fn := closure.Fn.(*ssa.Function)
	outer, unknownOuter := mapInvocationOuter(fn, closure, outer)
	key := mapInvocationKey{callee: fn, closure: closure, outer: outer, unknownOuter: unknownOuter}
	if frame := resolver.frames[key]; frame != nil {
		return frame
	}
	frame := &mapInvocationFrame{
		function: fn, closure: closure, outer: outer, unknownOuter: unknownOuter, capture: true,
		within: mapInvocationWithin(fn, nil, outer),
	}
	resolver.frames[key] = frame
	return frame
}

func (resolver *mapDependencyInvocations) runtimeValue(root, site ssa.CallInstruction, handoff mapInvocationTarget, at int, found *[]*ssa.Function) {
	values, complete := resolver.values(root, handoff.frame.args[at], map[mapInvocationValue]int{})
	for _, value := range values {
		if projection, ok := resolver.projection(root, value, map[mapInvocationValue]bool{}); ok {
			projection.bindArguments = len(handoff.frame.args) > at+1
			resolver.addEffect(root, projection)
			continue
		}
		fn, closure := mapCallable(value)
		if fn == nil {
			complete = complete && mapNilCallback(value.value)
			continue
		}
		if !resolver.dependency(fn) && !slices.Contains(*found, fn) {
			*found = append(*found, fn)
		}
		outer, unknownOuter := mapInvocationOuter(fn, closure, value.frame)
		key := mapInvocationKey{site: site, caller: handoff.frame, callee: fn, closure: closure, outer: outer, runtime: true, unknownOuter: unknownOuter}
		frame := resolver.frames[key]
		if frame == nil {
			origin := handoff.function
			if generic := origin.Origin(); generic != nil {
				origin = generic
			}
			var arguments []mapInvocationValue
			if origin.Pkg != nil && origin.Pkg.Pkg.Path() == "runtime" && origin.Name() == "AddCleanup" && len(handoff.frame.args) > 2 {
				arguments = append(arguments, resolver.frameArgument(fn, handoff.frame.args[2]))
			}
			frame = &mapInvocationFrame{
				function: fn, args: arguments, closure: closure, outer: outer, unknownOuter: unknownOuter,
				within: mapInvocationWithin(fn, arguments, outer),
			}
			resolver.frames[key] = frame
		}
		if resolver.writer(fn) {
			resolver.write(root)
		} else {
			resolver.walkTarget(root, site, mapInvocationTarget{fn, frame}, found)
		}
	}
	if !complete {
		resolver.unresolved(root, site, "incomplete runtime callback")
	}
}

func (resolver *mapDependencyInvocations) projection(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]bool) (mapInvocationProjection, bool) {
	if ref.value == nil || active[ref] {
		return mapInvocationProjection{}, false
	}
	active[ref] = true
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.projection(root, bound, active)
	}
	switch value := ref.value.(type) {
	case *mapProjectedValue:
		return value.effect, true
	case *ssa.Parameter:
		if ref.frame != nil {
			return mapInvocationProjection{}, false
		}
		for owner := root.Parent(); owner != nil; owner = owner.Parent() {
			if owner == value.Parent() {
				return mapInvocationProjection{position: value.Pos()}, true
			}
		}
	case *ssa.FieldAddr:
		projection, ok := resolver.projection(root, mapInvocationValue{value.X, ref.frame}, active)
		if ok {
			structure, known := mapDereference(value.X.Type()).Underlying().(*types.Struct)
			if known && value.Field < structure.NumFields() {
				projection.fields = append(projection.fields, structure.Field(value.Field).Name())
				return projection, true
			}
		}
	case *ssa.Field:
		projection, ok := resolver.projection(root, mapInvocationValue{value.X, ref.frame}, active)
		if ok {
			structure, known := types.Unalias(value.X.Type()).Underlying().(*types.Struct)
			if known && value.Field < structure.NumFields() {
				projection.fields = append(projection.fields, structure.Field(value.Field).Name())
				return projection, true
			}
		}
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return resolver.projection(root, mapInvocationValue{value.X, ref.frame}, active)
		}
	case *ssa.ChangeType:
		return resolver.projection(root, mapInvocationValue{value.X, ref.frame}, active)
	case *ssa.Convert:
		return resolver.projection(root, mapInvocationValue{value.X, ref.frame}, active)
	}
	return mapInvocationProjection{}, false
}

func (resolver *mapDependencyInvocations) addEffect(root ssa.CallInstruction, projection mapInvocationProjection) {
	if resolver.producing == 0 {
		for _, result := range resolver.collecting {
			result.residual = true
		}
	}
	for _, prior := range resolver.effects[root] {
		if prior.position == projection.position && prior.method == projection.method && prior.bindArguments == projection.bindArguments &&
			prior.elements == projection.elements && slices.Equal(prior.fields, projection.fields) {
			return
		}
	}
	projection.fields = slices.Clone(projection.fields)
	resolver.effects[root] = append(resolver.effects[root], projection)
}

func (resolver *mapDependencyInvocations) unresolved(root, site ssa.CallInstruction, detail string) {
	for _, result := range resolver.collecting {
		result.complete = false
	}
	key := mapInvocationFailure{root, site}
	if resolver.reported[key] {
		return
	}
	resolver.reported[key] = true
	resolver.failures = append(resolver.failures, fmt.Errorf("%s: unresolved graph-relevant %s in %s (inner %s in %s)",
		root.Parent().Prog.Fset.Position(root.Pos()), detail, root.Parent(),
		site.Parent().Prog.Fset.Position(site.Pos()), strings.TrimSpace(site.Parent().String())))
}

// A map stored in a global can be updated through a later global load. Those
// updates are not referrers of the original MakeMap, so inspect the indexed
// global aliases rather than claiming that the literal was the whole state.
func (resolver *mapDependencyInvocations) globalMapUses(root ssa.CallInstruction, global *ssa.Global, key ssa.Value, keys bool, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	identity := mapInvocationValue{value: global}
	if stamp := active[identity]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return nil, false
	}
	resolver.clock++
	active[identity] = resolver.clock
	defer delete(active, identity)
	var found []mapInvocationValue
	complete := true
	for _, instruction := range resolver.referrers(global) {
		load, read := instruction.(*ssa.UnOp)
		if !read {
			if _, definition := instruction.(*ssa.Store); !definition {
				if _, debug := instruction.(*ssa.DebugRef); !debug {
					complete = false
				}
			}
			continue
		}
		for _, use := range resolver.referrers(load) {
			switch use := use.(type) {
			case *ssa.Lookup, *ssa.Range, *ssa.DebugRef:
			case *ssa.MapUpdate:
				if left, ok := key.(*ssa.Const); ok {
					if right, ok := use.Key.(*ssa.Const); ok && left.Value != nil && right.Value != nil &&
						!constant.Compare(left.Value, token.EQL, right.Value) {
						continue
					}
				}
				entry := use.Value
				if keys {
					entry = use.Key
				}
				values, known := resolver.values(root, mapInvocationValue{value: entry}, active)
				found = append(found, values...)
				complete = complete && known
			default:
				complete = false
			}
		}
	}
	return found, complete
}

func mapInvocationArgument(site ssa.CallInstruction, at int) ssa.Value {
	if site.Common().IsInvoke() {
		if at == 0 {
			return site.Common().Value
		}
		at--
	}
	if at < len(site.Common().Args) {
		return site.Common().Args[at]
	}
	return nil
}

func (resolver *mapDependencyInvocations) box(value mapInvocationValue, typ types.Type) {
	if slices.ContainsFunc(resolver.boxed[value], func(prior types.Type) bool { return types.Identical(prior, typ) }) {
		return
	}
	resolver.boxed[value] = append(resolver.boxed[value], typ)
	resolver.grown = resolver.grown || resolver.boxedRead[value]
}

func (resolver *mapDependencyInvocations) boxes(value mapInvocationValue) []types.Type {
	resolver.boxedRead[value] = true
	if possible := resolver.boxed[value]; len(possible) != 0 {
		return possible
	}
	return []types.Type{value.value.Type()}
}

func (resolver *mapDependencyInvocations) receiverMatches(value mapInvocationValue, receiver types.Type) bool {
	possible := resolver.boxes(value)
	for _, actual := range possible {
		if types.Identical(actual, receiver) {
			return true
		}
		if pointer, ok := types.Unalias(actual).(*types.Pointer); ok && types.Identical(pointer.Elem(), receiver) {
			return true
		}
	}
	return false
}

func (resolver *mapDependencyInvocations) asserted(root ssa.CallInstruction, ref mapInvocationValue, asserted types.Type, active map[mapInvocationValue]int) ([]mapInvocationValue, bool) {
	values, complete := resolver.values(root, ref, active)
	var found []mapInvocationValue
	for _, value := range values {
		if _, formal := resolver.projection(root, value, map[mapInvocationValue]bool{}); formal {
			found = append(found, value)
			continue
		}
		possible := resolver.boxes(value)
		for _, actual := range possible {
			matches := types.Identical(actual, asserted)
			if iface, ok := types.Unalias(asserted).Underlying().(*types.Interface); ok {
				matches = types.Implements(actual, iface)
			}
			if matches {
				found = append(found, value)
				break
			}
		}
	}
	return found, complete
}

// A known branch can rule out a mutation, but an unknown branch keeps both
// successors. Phi producers are still resolved leaf by leaf independently.
func (resolver *mapDependencyInvocations) reachable(root ssa.CallInstruction, frame *mapInvocationFrame) map[*ssa.BasicBlock]bool {
	if known := resolver.blocks[frame]; known != nil {
		return known
	}
	all := func() map[*ssa.BasicBlock]bool {
		found := map[*ssa.BasicBlock]bool{}
		for _, block := range frame.function.Blocks {
			found[block] = true
		}
		return found
	}
	if stamp := resolver.blockBusy[frame]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return all()
	}
	resolver.clock++
	resolver.blockBusy[frame] = resolver.clock
	defer delete(resolver.blockBusy, frame)
	before := resolver.effects[root]
	defer func() { resolver.effects[root] = before }()
	resolver.producing++
	defer func() { resolver.producing-- }()
	found := map[*ssa.BasicBlock]bool{}
	if len(frame.function.Blocks) == 0 {
		return found
	}
	pending := []*ssa.BasicBlock{frame.function.Blocks[0]}
	for len(pending) > 0 {
		block := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if found[block] {
			continue
		}
		found[block] = true
		if len(block.Instrs) > 0 {
			if branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok {
				if value, known := resolver.boolean(root, mapInvocationValue{branch.Cond, frame}, map[mapInvocationValue]bool{}); known {
					at := 1
					if value {
						at = 0
					}
					pending = append(pending, block.Succs[at])
					continue
				}
			}
		}
		pending = append(pending, block.Succs...)
	}
	resolver.blocks[frame] = found
	return found
}

func (resolver *mapDependencyInvocations) boolean(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]bool) (bool, bool) {
	if ref.value == nil || active[ref] {
		return false, false
	}
	active[ref] = true
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.boolean(root, bound, active)
	}
	switch value := ref.value.(type) {
	case *ssa.Const:
		if value.Value != nil && value.Value.Kind() == constant.Bool {
			return constant.BoolVal(value.Value), true
		}
	case *ssa.UnOp:
		if value.Op == token.NOT {
			found, known := resolver.boolean(root, mapInvocationValue{value.X, ref.frame}, active)
			return !found, known
		}
	case *ssa.BinOp:
		if value.Op == token.EQL || value.Op == token.NEQ {
			other := value.X
			if mapNilCallback(value.X) {
				other = value.Y
			} else if !mapNilCallback(value.Y) {
				return false, false
			}
			nilValue, known := resolver.nilValue(root, mapInvocationValue{other, ref.frame}, map[mapInvocationValue]int{})
			if value.Op == token.NEQ {
				nilValue = !nilValue
			}
			return nilValue, known
		}
	}
	return false, false
}

// mapNilness is what a nil check knows of a value. Its zero value marks a call
// whose nilness is not memoized yet.
type mapNilness uint8

const (
	mapNilnessUnknown mapNilness = iota + 1
	mapNilnessNil
	mapNilnessSet
)

// nilValue reports whether ref is nil and whether that is known. Its active
// entries hold the clock stamp at which each value began, as values' do.
func (resolver *mapDependencyInvocations) nilValue(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]int) (bool, bool) {
	switch resolver.nilness(root, ref, active) {
	case mapNilnessNil:
		return true, true
	case mapNilnessSet:
		return false, true
	}
	return false, false
}

// A call's nilness is known only if its targets are complete, each target
// returns a result, and every returned source is known and agrees. A cycle
// cut, an incomplete target set or one unknown source leaves it unknown. The
// answer for a call is memoized under result's rule: only once it depends on
// no cut older than its own evaluation. The first unknown or disagreeing
// source ends the visit, and sources that need a further call or binding
// lookup are visited after the others.
func (resolver *mapDependencyInvocations) nilness(root ssa.CallInstruction, ref mapInvocationValue, active map[mapInvocationValue]int) mapNilness {
	if ref.value == nil {
		return mapNilnessUnknown
	}
	if stamp := active[ref]; stamp != 0 {
		resolver.low = min(resolver.low, stamp)
		return mapNilnessUnknown
	}
	call, memoized := ref.value.(*ssa.Call)
	if memoized {
		if prior := resolver.nilnesses[ref]; prior != 0 {
			return prior
		}
	}
	resolver.clock++
	stamp := resolver.clock
	active[ref] = stamp
	defer delete(active, ref)
	if bound, ok := ref.binding(); ok {
		return resolver.nilness(root, bound, active)
	}
	switch value := ref.value.(type) {
	case *ssa.MakeInterface, *ssa.MakeClosure, *ssa.Function, *ssa.Alloc, *ssa.MakeMap, *ssa.MakeSlice:
		return mapNilnessSet
	case *ssa.Const:
		if mapNilCallback(value) {
			return mapNilnessNil
		}
		return mapNilnessSet
	}
	if !memoized {
		return mapNilnessUnknown
	}
	saved := resolver.low
	resolver.low = int(^uint(0) >> 1)
	var found mapNilness
	complete := resolver.visitReturnSources(root, call, ref.frame, 0, mapLateNilSource, func(source mapInvocationValue) bool {
		next := resolver.nilness(root, source, active)
		if next == mapNilnessUnknown || found != 0 && next != found {
			found = mapNilnessUnknown
			return false
		}
		found = next
		return true
	})
	if !complete || found == 0 {
		found = mapNilnessUnknown
	}
	if resolver.low >= stamp {
		resolver.nilnesses[ref] = found
	}
	resolver.low = min(saved, resolver.low)
	return found
}

// mapLateNilSource names the returned sources whose nilness needs a further
// call or binding lookup.
func mapLateNilSource(value ssa.Value) bool {
	switch value.(type) {
	case *ssa.Call, *ssa.Parameter, *ssa.FreeVar:
		return true
	}
	return false
}
