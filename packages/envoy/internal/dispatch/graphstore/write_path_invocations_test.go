package graphstore

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

// The resolver summarises each function once, over facts that name no caller.
// A fact is an input of the function (its parameters, then its free
// variables), a cell that the function or a callee allocates (named by the
// allocation and the chain of call sites below the function that made it), a
// global, a function or a closure with the facts of its captures, nil, a
// constant boolean, plain data, a value read from memory or returned by a call
// that the function cannot resolve, or an unknown value at a named position.
//
// A summary holds the facts each Return gives, the stores the function makes
// into inputs, cells and globals, the graph writes it reaches, the calls it
// cannot resolve itself (a call of an input, of a value read from a cell that
// escapes it, or of a value no fact names), and the unknown facts it meets.
// Each of them is held under the guard of its block: the nilness or boolean
// of an input that decides the branch. A caller applies the summary at a call
// by putting its own facts for the inputs, prefixing the call site to each cell
// the callee made, and resolving each residual call whose callee is now known.
// Two calls of one factory therefore keep two cells.
//
// Functions are summarised on demand, from the repository's call sites down;
// a function in a recursive cycle is summarised with its cycle to a fixed
// point, and a value a recursive call returns stays unknown. A recursive call
// whose inputs read below what its caller was passed is kept as a deferred
// application (mapEffectRecursion), applied where a caller grounds them. A
// package initializer is summarised once, in its own heap: no importing
// initializer applies it, and its execution is settled apart
// (initialization). A prepass of reverse reachability from graph writers,
// runtime handoffs and bodies that may invoke what they are given marks the
// functions that may affect the inventory; an unknown fact is a failure,
// naming its root call and its inner site, only where the call graph shows
// it could reach one of them. A second marks the functions that may store
// code into memory they did not allocate (mutating), which no relevance
// prune drops.
type mapDependencyInvocations struct {
	graph      *callgraph.Graph
	program    *ssa.Program
	dependency func(*ssa.Function) bool
	writer     func(*ssa.Function) bool
	// relevant holds each function that may reach a graph writer, a runtime
	// handoff, or a body Go cannot read that takes a function.
	relevant map[*ssa.Function]bool
	// mutating holds each function that may store a value that can hold code
	// into memory it did not allocate itself, and each of its callers: what
	// a later read finds can depend on applying it, whatever its signature.
	mutating     map[*ssa.Function]bool
	runtimeSites map[ssa.CallInstruction]bool
	opaqueSites  map[ssa.CallInstruction]bool
	callees      map[*ssa.Function]map[ssa.CallInstruction][]*ssa.Function
	// globalUses holds, for each global, the functions that may store into
	// it or let its address leave (its address users); globalReaders those
	// that only read its value, which may store through what it holds.
	globalUses    map[*ssa.Global][]*ssa.Function
	globalReaders map[*ssa.Global][]*ssa.Function
	methodObjects map[string]*types.Func
	codeTypes     typeutil.Map
	// sizes measures types for fits.
	sizes types.Sizes

	facts     map[mapFactKey]*mapFact
	sets      map[string]*mapFactSet
	lists     map[mapSetListKey]*mapSetList
	chains    map[mapSiteChainKey]*mapSiteChain
	literals  map[mapGuardLiteral]*mapGuardTerm
	guards    map[string]*mapGuard
	canonical typeutil.Map
	empty     *mapFactSet
	nextID    int

	summaries map[*ssa.Function]*mapSummary
	stack     []*mapSummary
	// evaluating is the summary whose pass is running: a summary its pass
	// reads is one it depends on, whichever summary tops the stack.
	evaluating *mapSummary
	globals    map[mapGlobalKey]*mapGlobalContents
	// resolving is set while roots and proofs are resolved, after the
	// summaries they read are built; only then is a global read.
	resolving    bool
	globalActive map[mapGlobalKey]bool
	// foreign holds the stores a function makes into a cell another function
	// made, which it reached through a global.
	foreign          map[*mapFact][]mapGlobalStore
	globalStores     []mapGlobalStore
	globalStoresRead int
	// The global fixed point (publishGlobals). globalUsersReady is set once
	// every function whose summary tells what a global that can hold code
	// holds, or what is stored through it, is summarised: its address users,
	// the readers of each global whose stored values can expose memory that
	// holds code, and each function in late. readersSkipped holds the bases
	// whose stores proved the other readers irrelevant; a taint on one makes
	// that proof stale. everyGlobalUser is set once foreign and leaked reach
	// their fixed point; only then is a global's contents kept. A store
	// through a global, or an escape of what one holds, that a summary built
	// after that adds names its function in late, which survives restart,
	// and makes the sweep run again.
	globalUsersReady bool
	everyGlobalUser  bool
	preparing        bool
	readersSkipped   map[*mapFact]bool
	readersInvalid   bool
	late             map[*ssa.Function]bool
	foreignBusy      bool
	foreignDirty     bool
	// leaked names, for each cell a global holds, a function whose summary
	// hands it to a body Go cannot read; leaks are the external effects that
	// may, leaking the values they hand on, and leaksRead how many of them
	// the fixed point has read.
	leaked    map[*mapFact]*ssa.Function
	leaks     []mapGlobalLeak
	leaking   map[*mapFact]bool
	leaksRead int
	// copying is set while a callee's store whose base already reads through
	// a global is applied: the callee's own summary indexes that store.
	copying bool
	// resultChains holds the chain of calls that names the cells a result
	// token's call makes; mergedResults each token more than one chain reached.
	resultChains  map[*mapFact]*mapSiteChain
	mergedResults map[*mapFact]bool
	// taints holds, for each cell and global, the paths inside it whose
	// unsafe.Pointer a conversion took; readers the summaries that read each
	// cell, and each global while roots are resolved. stale is set when a
	// finished reader read a location before its taint, so the sweep runs
	// again (restart).
	taints  map[*mapFact][]mapTaint
	readers map[*mapFact]map[*mapSummary]bool
	stale   bool
	// loading holds each read in progress; reads the reads of the outermost
	// read in progress (loadAt), and readPool the scopes free for reuse.
	// loadCuts counts the reads that got a value still being found, so a
	// result computed from one is not kept.
	loading  map[mapLoadKey]bool
	reads    *mapLoadScope
	readPool []*mapLoadScope
	loadCuts int
	// relevantSignatures are the function types of relevant code, and
	// boxedRelevant the types boxed into an interface that can hold it
	// (mayHoldRelevant).
	relevantSignatures typeutil.Map
	boxedRelevant      []types.Type
	relevantTypes      typeutil.Map
	// applying holds each application in progress, with what it has found so
	// far; applied counts, for each summary, its applications in progress.
	applying map[mapApplication]*mapPending
	applied  map[*mapSummary]int

	roots       map[ssa.CallInstruction]*mapRootResult
	reported    map[mapInvocationFailure]bool
	failures    []error
	invocations map[mapInvocationKey]*mapTypedInvocation
	// expanding counts the proofs being built of each function in each heap.
	expanding map[mapInvocationPair]int
	quiet     map[*ssa.Function]*mapTypedInvocation
	// initializing is the package initializer whose execution is settled,
	// which each failure it meets names.
	initializing *ssa.Function

	// copyIDs is copyStores' scratch: a request's sorted base and value ids.
	copyIDs []int
	// counts are the measurements the diagnostic reports.
	counts mapResolverCounts
	// trace is a temporary write-path trace, nil unless TestWritePathMapTrace attaches one.
	trace *mapTrace
}

type mapResolverCounts struct {
	summaries, passes, updates, facts, sets, storesHeld, callsHeld int
	programPoints, residuals, unknowns, roots, invocations         int
	// instructions are those of the summarised functions; populated counts
	// the summaries with a return, a store or an effect.
	instructions, populated int
	// pruneDropped and pruneKept count the unresolved callees the call-graph
	// prune left without a finding, and those it kept as findings.
	pruneDropped, pruneKept int
	// sweeps counts the runs a new taint started again (restart).
	sweeps int
	// copiesSkipped counts the callee store copies a summary had completed
	// already (copyStores).
	copiesSkipped int
}

type mapInvocationFailure struct {
	root  ssa.Instruction
	inner ssa.Instruction
}

// A projection names an exact input leaf a root call invokes: a parameter of
// the root's function or of a function enclosing it, with the fields selected
// from it. The source layer applies the same parameter and field selection to
// its SQL call environment.
type mapInvocationProjection struct {
	position      token.Pos
	fields        []string
	method        string
	bindArguments bool
	elements      bool
}

type mapFactKind uint8

const (
	mapFactUnknown mapFactKind = iota
	mapFactNil
	mapFactData
	mapFactBool
	mapFactFunc
	mapFactClosure
	mapFactInput
	mapFactCell
	mapFactGlobal
	// mapFactAddress is the address of path inside the object base points to.
	mapFactAddress
	// mapFactLoad is the value at path inside the object base points to.
	mapFactLoad
	// mapFactSelect is the value at path inside the value base.
	mapFactSelect
	// mapFactResult is what a call the summary could not resolve returns.
	mapFactResult
	// mapFactUnsafe is unsafe.Pointer(p), for a pointer p whose target can
	// hold code: it names path inside the location base names, and value is
	// the conversion, which tainted that location.
	mapFactUnsafe
	// mapFactBounded is a pointer made from a mapFactUnsafe, through field
	// selection and constant indexing only: it names only that location.
	mapFactBounded
	// mapFactTainted is a value read from a location a conversion tainted:
	// whatever bits were written there, by any alias of that unsafe.Pointer.
	mapFactTainted
)

// mapFact is interned: two facts are equal exactly when their pointers are.
type mapFact struct {
	id    int
	kind  mapFactKind
	fn    *ssa.Function
	value ssa.Value
	site  ssa.CallInstruction
	index int
	path  string
	base  *mapFact
	args  *mapSetList
	sites *mapSiteChain
	typ   types.Type
	pos   token.Pos
}

type mapFactKey struct {
	kind  mapFactKind
	fn    *ssa.Function
	value ssa.Value
	site  ssa.CallInstruction
	index int
	path  string
	base  *mapFact
	args  *mapSetList
	sites *mapSiteChain
	typ   types.Type
	pos   token.Pos
}

// mapFactSet is an interned set of facts, sorted by id.
type mapFactSet struct {
	facts []*mapFact
}

type mapSetList struct {
	set  *mapFactSet
	next *mapSetList
	len  int
}

type mapSetListKey struct {
	set  *mapFactSet
	next *mapSetList
}

// mapSiteChain names the calls, outermost first, through which a cell came
// from its allocation into the function whose fact names it.
type mapSiteChain struct {
	site ssa.CallInstruction
	next *mapSiteChain
}

type mapSiteChainKey struct {
	site ssa.CallInstruction
	next *mapSiteChain
}

func (resolver *mapDependencyInvocations) intern(key mapFactKey) *mapFact {
	if key.typ != nil {
		if prior, ok := resolver.canonical.At(key.typ).(types.Type); ok {
			key.typ = prior
		} else {
			resolver.canonical.Set(key.typ, key.typ)
		}
	}
	if fact := resolver.facts[key]; fact != nil {
		return fact
	}
	resolver.nextID++
	fact := &mapFact{
		id: resolver.nextID, kind: key.kind, fn: key.fn, value: key.value, site: key.site, index: key.index,
		path: key.path, base: key.base, args: key.args, sites: key.sites, typ: key.typ, pos: key.pos,
	}
	resolver.facts[key] = fact
	resolver.counts.facts++
	return fact
}

func (resolver *mapDependencyInvocations) unknown(position token.Pos, reason string) *mapFact {
	return resolver.intern(mapFactKey{kind: mapFactUnknown, pos: position, path: reason})
}

func (resolver *mapDependencyInvocations) data(typ types.Type) *mapFact {
	return resolver.intern(mapFactKey{kind: mapFactData, typ: typ})
}

func (resolver *mapDependencyInvocations) set(facts []*mapFact) *mapFactSet {
	if len(facts) == 0 {
		return resolver.empty
	}
	sorted := slices.Clone(facts)
	slices.SortFunc(sorted, func(a, b *mapFact) int { return a.id - b.id })
	sorted = slices.Compact(sorted)
	var key strings.Builder
	for _, fact := range sorted {
		key.WriteString(strconv.Itoa(fact.id))
		key.WriteByte(',')
	}
	if prior := resolver.sets[key.String()]; prior != nil {
		return prior
	}
	interned := &mapFactSet{facts: slices.Clip(sorted)}
	resolver.sets[key.String()] = interned
	resolver.counts.sets++
	return interned
}

func (resolver *mapDependencyInvocations) list(sets []*mapFactSet) *mapSetList {
	var list *mapSetList
	for at := len(sets) - 1; at >= 0; at-- {
		key := mapSetListKey{sets[at], list}
		prior := resolver.lists[key]
		if prior == nil {
			length := 1
			if list != nil {
				length += list.len
			}
			prior = &mapSetList{set: sets[at], next: list, len: length}
			resolver.lists[key] = prior
		}
		list = prior
	}
	return list
}

func (list *mapSetList) sets() []*mapFactSet {
	var sets []*mapFactSet
	for ; list != nil; list = list.next {
		sets = append(sets, list.set)
	}
	return sets
}

func (resolver *mapDependencyInvocations) chain(site ssa.CallInstruction, next *mapSiteChain) *mapSiteChain {
	key := mapSiteChainKey{site, next}
	if prior := resolver.chains[key]; prior != nil {
		return prior
	}
	chain := &mapSiteChain{site: site, next: next}
	resolver.chains[key] = chain
	return chain
}

func (chain *mapSiteChain) holds(site ssa.CallInstruction) bool {
	for ; chain != nil; chain = chain.next {
		if chain.site == site {
			return true
		}
	}
	return false
}

// union adds the facts of from to into, keeping order, and reports a change.
func mapUnion(into *[]*mapFact, from ...*mapFact) bool {
	changed := false
	for _, fact := range from {
		if fact != nil && !slices.Contains(*into, fact) {
			*into = append(*into, fact)
			changed = true
		}
	}
	return changed
}

// mapTypeHoldsCode reports whether a value of typ can hold or reach a function
// value or a value with methods: a function, any interface, an unsafe pointer,
// or a composite of one of them. A value of another type is plain data.
func (resolver *mapDependencyInvocations) typeHoldsCode(typ types.Type) bool {
	if known, ok := resolver.codeTypes.At(typ).(bool); ok {
		return known
	}
	resolver.codeTypes.Set(typ, true) // A recursive type holds code until shown otherwise.
	holds := mapTypeHoldsCode(resolver, typ)
	resolver.codeTypes.Set(typ, holds)
	return holds
}

func mapTypeHoldsCode(resolver *mapDependencyInvocations, typ types.Type) bool {
	switch typ := types.Unalias(typ).Underlying().(type) {
	case *types.Signature, *types.Interface:
		return true
	case *types.Basic:
		return typ.Kind() == types.UnsafePointer
	case *types.Pointer:
		return resolver.typeHoldsCode(typ.Elem())
	case *types.Slice:
		return resolver.typeHoldsCode(typ.Elem())
	case *types.Array:
		return resolver.typeHoldsCode(typ.Elem())
	case *types.Chan:
		return resolver.typeHoldsCode(typ.Elem())
	case *types.Map:
		return resolver.typeHoldsCode(typ.Key()) || resolver.typeHoldsCode(typ.Elem())
	case *types.Struct:
		for at := range typ.NumFields() {
			if resolver.typeHoldsCode(typ.Field(at).Type()) {
				return true
			}
		}
	case *types.Tuple:
		for at := range typ.Len() {
			if resolver.typeHoldsCode(typ.At(at).Type()) {
				return true
			}
		}
	case *types.TypeParam:
		return true
	}
	return false
}

// A guard literal says that an input-derived fact is nil (or not), or that it
// is true (or false). A guard is the conjunction of its literals; a nil guard
// always holds.
type mapGuardLiteral struct {
	fact    *mapFact
	nilness bool
	want    bool
}

type mapGuardTerm struct {
	mapGuardLiteral
	id int
}

type mapGuard struct {
	terms []*mapGuardTerm
}

type mapEffectKind uint8

const (
	// mapEffectWrite: the function reaches a graph writer.
	mapEffectWrite mapEffectKind = iota
	// mapEffectCall: the function calls callee, which it cannot resolve.
	mapEffectCall
	// mapEffectExternal: a body Go cannot read receives callee, which may be a
	// function it invokes.
	mapEffectExternal
	// mapEffectUnknown: an unknown fact that could change the inventory.
	mapEffectUnknown
	// mapEffectTaint: the function took unsafe.Pointer of path inside the
	// location callee names, at the conversion at.
	mapEffectTaint
	// mapEffectRecursion: the function applies a summary still being built,
	// a call of callee's function with args as its inputs, which read below
	// what the caller was passed. The application is made where the inputs
	// are grounded (mapGrounded), so a finite structure a caller passes is
	// read whole; inputs that never are leave the call to its root's binding,
	// which refuses a recursive one.
	mapEffectRecursion
)

// A residual effect names the chain of calls, from the summarised function
// down to the inner call, through which it came; a call it resolves later
// names the cells it makes by that chain. recursive marks an effect whose
// cells no one chain names: a recursive call would repeat a site, or more than
// one chain reaches the same effect. Those cells stay unknown, so no two are
// merged and no count of chains grows with the paths through the program.
type mapEffect struct {
	kind      mapEffectKind
	callee    *mapFact
	method    string
	args      *mapSetList
	site      ssa.CallInstruction
	chain     *mapSiteChain
	recursive bool
	guard     *mapGuard
	detail    string
	// at is the instruction an unknown fact was met at, when it is no call.
	at ssa.Instruction
	// path is the path inside callee's location a taint names.
	path string
}

// mapEffectKey is an effect's identity: all of it but its chain.
type mapEffectKey struct {
	kind   mapEffectKind
	callee *mapFact
	method string
	args   *mapSetList
	site   ssa.CallInstruction
	guard  *mapGuard
	detail string
	at     ssa.Instruction
	path   string
}

func (effect *mapEffect) key() mapEffectKey {
	return mapEffectKey{effect.kind, effect.callee, effect.method, effect.args, effect.site, effect.guard, effect.detail, effect.at, effect.path}
}

// where is the instruction an effect names in a failure.
func (effect *mapEffect) where() ssa.Instruction {
	if effect.at != nil {
		return effect.at
	}
	return effect.site
}

// merge records that again reached effect's identity, and reports whether
// effect changed.
func (effect *mapEffect) merge(again *mapEffect) bool {
	if effect.recursive || effect.chain == again.chain && !again.recursive {
		return false
	}
	effect.recursive = true
	return true
}

type mapStore struct {
	base  *mapFact
	path  string
	value *mapFact
	guard *mapGuard
}

// mapTarget is one function a call applies, with the facts of its inputs in
// the calling function's terms; dynamic when a value, not the code, names it.
type mapTarget struct {
	fn      *ssa.Function
	inputs  *mapSetList
	dynamic bool
	chain   *mapSiteChain
	// heap is the function whose terms inputs are in, when it is not the
	// function of the call: the enclosing function a closure's root lifts to.
	heap *ssa.Function
	// recursive marks a target its call applies under the cycle rule.
	recursive bool
}

// mapOutcome is what a call does, in the terms of the function that holds it.
type mapOutcome struct {
	effects []*mapEffect
	seen    map[mapEffectKey]*mapEffect
	targets []mapTarget
	invoked []*ssa.Function
}

type mapCallRecord struct {
	site    ssa.CallInstruction
	guard   *mapGuard
	args    *mapSetList
	outcome *mapOutcome
}

type mapSummary struct {
	fn         *ssa.Function
	state      int
	index, low int
	inputs     int
	values     map[ssa.Value][]*mapFact
	tuples     map[ssa.Value][][]*mapFact
	closures   map[*ssa.MakeClosure][]*mapFact
	guards     []*mapGuard
	reached    []bool
	returns    [][]*mapFact
	stores     []*mapStore
	storeSet   map[mapStore]bool
	// copies holds each callee store copy request applyOnce completed into
	// this summary (copyStores); it lives exactly as long as storeSet.
	copies map[mapCopyKey][]mapCopyRequest
	// byBase holds stores by their base, so a read scans only its object's.
	byBase    map[*mapFact][]*mapStore
	effects   []*mapEffect
	effectSet map[mapEffectKey]*mapEffect
	invoked   []*ssa.Function
	calls     map[ssa.CallInstruction]*mapCallRecord
	// escaped holds each fact that leaves the function: mapEscapeGlobal when
	// only through a global, mapEscapeOther otherwise.
	escaped   map[*mapFact]uint8
	changed   bool
	recursive bool
	// component is the root of the component the summary was finished with.
	component *mapSummary
}

const (
	mapEscapeGlobal uint8 = 1 << iota
	mapEscapeOther
)

type mapGlobalContents struct {
	facts []*mapFact
}

type mapGlobalKey struct {
	global *ssa.Global
	path   string
}

// mapInvocationKey is a proof's identity: its function, its heap and its
// exact inputs, and whether the cycle rule built it.
type mapInvocationKey struct {
	fn        *ssa.Function
	heap      *ssa.Function
	inputs    *mapSetList
	recursive bool
}

type mapInvocationPair struct {
	fn, heap *ssa.Function
}

// mapRootResult is a repository call resolved in its own function, whose
// inputs stay unbound: a call of one of them is a projection. bind is set
// when a recursive application reads below those inputs: the source layer
// then binds the call itself.
type mapRootResult struct {
	writes, closed, bind bool
	projections          []mapInvocationProjection
	invoked              []*ssa.Function
	targets              []mapTarget
}

func newMapDependencyInvocations(program *ssa.Program, graph *callgraph.Graph, dependency func(*ssa.Function) bool, writer func(*ssa.Function) bool) *mapDependencyInvocations {
	resolver := &mapDependencyInvocations{
		graph: graph, program: program, dependency: dependency, writer: writer, relevant: map[*ssa.Function]bool{},
		mutating:     map[*ssa.Function]bool{},
		runtimeSites: map[ssa.CallInstruction]bool{}, opaqueSites: map[ssa.CallInstruction]bool{},
		callees:    map[*ssa.Function]map[ssa.CallInstruction][]*ssa.Function{},
		globalUses: map[*ssa.Global][]*ssa.Function{}, globalReaders: map[*ssa.Global][]*ssa.Function{},
		methodObjects: map[string]*types.Func{},
		sizes:         types.SizesFor("gc", runtime.GOARCH),
		facts:         map[mapFactKey]*mapFact{}, sets: map[string]*mapFactSet{}, lists: map[mapSetListKey]*mapSetList{},
		chains: map[mapSiteChainKey]*mapSiteChain{}, literals: map[mapGuardLiteral]*mapGuardTerm{},
		guards: map[string]*mapGuard{}, empty: &mapFactSet{},
		summaries: map[*ssa.Function]*mapSummary{}, globals: map[mapGlobalKey]*mapGlobalContents{},
		foreign: map[*mapFact][]mapGlobalStore{}, roots: map[ssa.CallInstruction]*mapRootResult{},
		resultChains: map[*mapFact]*mapSiteChain{}, mergedResults: map[*mapFact]bool{},
		globalActive: map[mapGlobalKey]bool{}, leaked: map[*mapFact]*ssa.Function{},
		readersSkipped: map[*mapFact]bool{}, late: map[*ssa.Function]bool{}, leaking: map[*mapFact]bool{},
		taints: map[*mapFact][]mapTaint{}, readers: map[*mapFact]map[*mapSummary]bool{}, loading: map[mapLoadKey]bool{},
		reported:    map[mapInvocationFailure]bool{},
		invocations: map[mapInvocationKey]*mapTypedInvocation{}, expanding: map[mapInvocationPair]int{},
		quiet:    map[*ssa.Function]*mapTypedInvocation{},
		applying: map[mapApplication]*mapPending{}, applied: map[*mapSummary]int{},
	}
	resolver.trace = mapTraceActive
	resolver.trace.begin(resolver)
	resolver.sets[""] = resolver.empty
	var queue []*ssa.Function
	mark := func(fn *ssa.Function) {
		if fn != nil && !resolver.relevant[fn] {
			resolver.relevant[fn] = true
			queue = append(queue, fn)
		}
	}
	// A body Go cannot read that takes a function may invoke what it is given,
	// and a runtime handoff (AfterFunc, AddCleanup) runs its callback later.
	// Their caller may reach a writer through them when the function it
	// passes may: a function or closure literal does when its own function is
	// relevant, which reverse reachability decides below; any other value may
	// be any function, so its caller is relevant at once. Neither body is a
	// seed itself: marking it would make each caller of every such body
	// relevant, whatever it passes, and so nearly all of the runtime.
	type literalHandoff struct{ caller, fn *ssa.Function }
	var literals []literalHandoff
	handoff := func(caller *ssa.Function, argument ssa.Value) {
		switch argument := argument.(type) {
		case *ssa.Function:
			literals = append(literals, literalHandoff{caller, argument})
		case *ssa.MakeClosure:
			if literal, ok := argument.Fn.(*ssa.Function); ok {
				literals = append(literals, literalHandoff{caller, literal})
			} else {
				mark(caller)
			}
		case *ssa.Const:
			if !argument.IsNil() {
				mark(caller)
			}
		default:
			mark(caller)
		}
	}
	for fn := range graph.Nodes {
		if fn == nil {
			continue
		}
		if writer(fn) {
			mark(fn)
		}
		// SSA Global.Referrers is intentionally nil. Index the functions that
		// may store into each global, or through what it holds, once: those
		// are the functions whose stores tell what the global holds. A load is
		// the one use that neither stores into the global nor lets its address
		// leave; what it reads may still be stored through.
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if !resolver.mutating[fn] && resolver.storesCodeAway(instruction) {
					resolver.mutating[fn] = true
				}
				var operands [8]*ssa.Value
				for _, operand := range instruction.Operands(operands[:0]) {
					if operand == nil {
						continue
					}
					global, ok := (*operand).(*ssa.Global)
					if !ok {
						continue
					}
					users := resolver.globalUses
					if load, ok := instruction.(*ssa.UnOp); ok && load.Op == token.MUL {
						users = resolver.globalReaders
					}
					if slices.Contains(users[global], fn) || !resolver.mayStoreThrough(instruction) {
						continue
					}
					users[global] = append(users[global], fn)
				}
				if site, ok := instruction.(ssa.CallInstruction); ok {
					for _, callee := range resolver.candidates(site) {
						if at := mapRuntimeCallback(callee); at >= 0 {
							resolver.runtimeSites[site] = true
							if at < len(site.Common().Args) {
								handoff(fn, site.Common().Args[at])
							} else {
								mark(fn)
							}
							continue
						}
						if len(callee.Blocks) > 0 || writer(callee) {
							continue
						}
						offset := 0
						if callee.Signature.Recv() != nil && !site.Common().IsInvoke() {
							offset = 1
						}
						arguments := site.Common().Args
						for at := range callee.Signature.Params().Len() {
							if _, callable := types.Unalias(callee.Signature.Params().At(at).Type()).Underlying().(*types.Signature); !callable {
								continue
							}
							resolver.opaqueSites[site] = true
							if offset+at >= len(arguments) {
								mark(fn)
								continue
							}
							handoff(fn, arguments[offset+at])
						}
					}
				}
			}
		}
	}
	closeReach := func() {
		for len(queue) > 0 {
			fn := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if node := graph.Nodes[fn]; node != nil {
				for _, edge := range node.In {
					mark(edge.Caller.Func)
				}
			}
		}
	}
	closeReach()
	for changed := true; changed; {
		changed = false
		for _, literal := range literals {
			if resolver.relevant[literal.fn] && !resolver.relevant[literal.caller] {
				mark(literal.caller)
				changed = true
			}
		}
		closeReach()
	}
	// Each caller of a function that may store code into memory it did not
	// allocate may do so too, through the call: dropping its application
	// would drop the store.
	var stores []*ssa.Function
	for fn := range resolver.mutating {
		stores = append(stores, fn)
	}
	for len(stores) > 0 {
		fn := stores[len(stores)-1]
		stores = stores[:len(stores)-1]
		if node := graph.Nodes[fn]; node != nil {
			for _, edge := range node.In {
				if caller := edge.Caller.Func; caller != nil && !resolver.mutating[caller] {
					resolver.mutating[caller] = true
					stores = append(stores, caller)
				}
			}
		}
	}
	// mayHoldRelevant reads these: the function types of relevant code and of
	// code that may store code (mutating), and the types boxed into an
	// interface anywhere whose methods are either, or that can hold such code
	// themselves. A body Go cannot read that is handed one may run it.
	for _, functions := range []map[*ssa.Function]bool{resolver.relevant, resolver.mutating} {
		for fn := range functions {
			signature := fn.Signature
			if signature.Recv() != nil {
				signature = types.NewSignatureType(nil, nil, nil, signature.Params(), signature.Results(), signature.Variadic())
			}
			resolver.relevantSignatures.Set(signature, true)
		}
	}
	var boxed []types.Type
	var seenBoxed typeutil.Map
	for fn := range graph.Nodes {
		if fn == nil {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if boxing, ok := instruction.(*ssa.MakeInterface); ok && seenBoxed.At(boxing.X.Type()) == nil {
					seenBoxed.Set(boxing.X.Type(), true)
					boxed = append(boxed, boxing.X.Type())
				}
			}
		}
	}
	// A type whose methods are relevant is relevant whatever else holds it;
	// one that holds relevant code may hold another boxed type that does.
	for at, typ := range boxed {
		if resolver.methodsRelevant(typ) {
			resolver.boxedRelevant = append(resolver.boxedRelevant, typ)
			boxed[at] = nil
		}
	}
	for grown := true; grown; {
		grown = false
		resolver.relevantTypes = typeutil.Map{}
		for at, typ := range boxed {
			if typ != nil && resolver.mayHoldRelevant(typ) {
				resolver.boxedRelevant = append(resolver.boxedRelevant, typ)
				boxed[at] = nil
				grown = true
			}
		}
	}
	resolver.relevantTypes = typeutil.Map{}
	return resolver
}

// storesCodeAway reports whether instruction may store a value that can hold
// code into memory its function did not allocate: through a parameter, a
// capture, a global, a call's result or a value read from memory. A store
// into the function's own object reaches a caller only through another such
// store, a result or a call, which the signature or the callee shows.
func (resolver *mapDependencyInvocations) storesCodeAway(instruction ssa.Instruction) bool {
	switch instruction := instruction.(type) {
	case *ssa.Store:
		return resolver.typeHoldsCode(instruction.Val.Type()) && !mapFresh(instruction.Addr)
	case *ssa.MapUpdate:
		return (resolver.typeHoldsCode(instruction.Value.Type()) || resolver.typeHoldsCode(instruction.Key.Type())) && !mapFresh(instruction.Map)
	case *ssa.Send:
		return resolver.typeHoldsCode(instruction.X.Type()) && !mapFresh(instruction.Chan)
	case *ssa.Call:
		// append and copy write into their first argument's array.
		builtin, ok := instruction.Call.Value.(*ssa.Builtin)
		if ok && (builtin.Name() == "append" || builtin.Name() == "copy") && len(instruction.Call.Args) > 0 {
			destination := instruction.Call.Args[0]
			return resolver.typeHoldsCode(destination.Type()) && !mapFresh(destination)
		}
	}
	return false
}

// mapFresh reports whether value is, or addresses a part of, an object its
// own function allocates.
func mapFresh(value ssa.Value) bool {
	switch value := value.(type) {
	case *ssa.Alloc, *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
		return true
	case *ssa.FieldAddr:
		return mapFresh(value.X)
	case *ssa.IndexAddr:
		return mapFresh(value.X)
	case *ssa.Slice:
		return mapFresh(value.X)
	case *ssa.ChangeType:
		return mapFresh(value.X)
	}
	return false
}

// mayStoreThrough reports whether a use of an address may store, through it
// or through a value read from it, something that can hold code.
func (resolver *mapDependencyInvocations) mayStoreThrough(use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.DebugRef:
		return false
	case *ssa.UnOp:
		if use.Op != token.MUL {
			return true
		}
		return resolver.valueMayStoreThrough(use)
	case *ssa.FieldAddr, *ssa.IndexAddr:
		return resolver.referrersMayStoreThrough(use.(ssa.Value), resolver.mayStoreThrough)
	}
	return true
}

// valueMayStoreThrough reports whether value, read from memory, may lead to
// a store of something that can hold code: it is only read, or it holds none.
func (resolver *mapDependencyInvocations) valueMayStoreThrough(value ssa.Value) bool {
	if !resolver.typeHoldsCode(value.Type()) {
		return false
	}
	return resolver.referrersMayStoreThrough(value, func(use ssa.Instruction) bool {
		switch use := use.(type) {
		case *ssa.DebugRef, *ssa.BinOp:
			return false
		case *ssa.FieldAddr, *ssa.IndexAddr:
			return resolver.mayStoreThrough(use)
		case *ssa.Field, *ssa.Index, *ssa.Lookup, *ssa.Extract, *ssa.TypeAssert, *ssa.Range, *ssa.Next,
			*ssa.ChangeType, *ssa.Convert, *ssa.ChangeInterface, *ssa.Slice, *ssa.UnOp:
			return resolver.valueMayStoreThrough(use.(ssa.Value))
		}
		return true
	})
}

func (resolver *mapDependencyInvocations) referrersMayStoreThrough(value ssa.Value, use func(ssa.Instruction) bool) bool {
	if value.Referrers() == nil {
		return true
	}
	for _, referrer := range *value.Referrers() {
		if use(referrer) {
			return true
		}
	}
	return false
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

// mayReach reports whether the call graph shows that site may run a function
// that reaches a graph writer, a runtime handoff or an unreadable invoker.
func (resolver *mapDependencyInvocations) mayReach(site ssa.CallInstruction) bool {
	// A site that may run a body Go cannot read that takes a function may
	// invoke whatever it passes.
	if resolver.runtimeSites[site] || resolver.opaqueSites[site] {
		return true
	}
	for _, fn := range resolver.candidates(site) {
		if resolver.relevant[fn] {
			return true
		}
	}
	return false
}

// mayAffect reports whether site may run a function mayReach names, or one
// that may store code into memory its caller can read (mutating): dropping
// a call that may resolve to it would drop those stores.
func (resolver *mapDependencyInvocations) mayAffect(site ssa.CallInstruction) bool {
	if resolver.mayReach(site) {
		return true
	}
	for _, fn := range resolver.candidates(site) {
		if resolver.mutating[fn] {
			return true
		}
	}
	return false
}

func (resolver *mapDependencyInvocations) term(literal mapGuardLiteral) *mapGuardTerm {
	if prior := resolver.literals[literal]; prior != nil {
		return prior
	}
	resolver.nextID++
	term := &mapGuardTerm{mapGuardLiteral: literal, id: resolver.nextID}
	resolver.literals[literal] = term
	return term
}

func (resolver *mapDependencyInvocations) guard(terms []*mapGuardTerm) *mapGuard {
	if len(terms) == 0 {
		return nil
	}
	sorted := slices.Clone(terms)
	slices.SortFunc(sorted, func(a, b *mapGuardTerm) int { return a.id - b.id })
	sorted = slices.Compact(sorted)
	var key strings.Builder
	for _, term := range sorted {
		key.WriteString(strconv.Itoa(term.id))
		key.WriteByte(',')
	}
	if prior := resolver.guards[key.String()]; prior != nil {
		return prior
	}
	interned := &mapGuard{terms: slices.Clip(sorted)}
	resolver.guards[key.String()] = interned
	return interned
}

func (guard *mapGuard) list() []*mapGuardTerm {
	if guard == nil {
		return nil
	}
	return guard.terms
}

func (resolver *mapDependencyInvocations) both(a, b *mapGuard) *mapGuard {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return resolver.guard(append(slices.Clone(a.terms), b.terms...))
}

// common is the guard that holds wherever a or b holds: their shared terms.
func (resolver *mapDependencyInvocations) common(a, b *mapGuard) *mapGuard {
	var shared []*mapGuardTerm
	for _, term := range a.list() {
		if slices.Contains(b.list(), term) {
			shared = append(shared, term)
		}
	}
	return resolver.guard(shared)
}

// mapSymbolic reports whether a fact stands for a value the caller supplies.
func mapSymbolic(fact *mapFact) bool {
	switch fact.kind {
	case mapFactInput, mapFactLoad, mapFactSelect, mapFactResult:
		return true
	}
	return false
}

// mayBeNil and mayBeSet say what a nil comparison can find of fact. A fact an
// interface boxed with its dynamic type is a non-nil interface.
func mapMayBeNil(fact *mapFact) bool {
	if fact.typ != nil {
		return false
	}
	switch fact.kind {
	case mapFactFunc, mapFactClosure, mapFactCell, mapFactGlobal, mapFactAddress, mapFactBool, mapFactUnsafe, mapFactBounded:
		return false
	case mapFactData:
		return true
	}
	return true
}

func mapMayBeSet(fact *mapFact) bool { return fact.kind != mapFactNil || fact.typ != nil }

func mapMayBe(fact *mapFact, want bool) bool {
	if fact.kind == mapFactBool {
		return (fact.index == 1) == want
	}
	return true
}

// branch decides whether the branch where facts meet a test can run: dead when
// no fact can meet it, and under a literal when only one caller-supplied fact can.
func (resolver *mapDependencyInvocations) branch(facts []*mapFact, nilness, want bool) (bool, *mapGuardTerm) {
	var symbolic []*mapFact
	possible := false
	for _, fact := range facts {
		meets := mapMayBe(fact, want)
		if nilness {
			meets = want && mapMayBeNil(fact) || !want && mapMayBeSet(fact)
		}
		if !meets {
			continue
		}
		possible = true
		if mapSymbolic(fact) {
			symbolic = append(symbolic, fact)
		} else {
			symbolic = append(symbolic, nil)
		}
	}
	if !possible {
		return false, nil
	}
	if len(symbolic) == 1 && symbolic[0] != nil {
		return true, resolver.term(mapGuardLiteral{fact: symbolic[0], nilness: nilness, want: want})
	}
	return true, nil
}

// condition decides one successor of an If in summary: whether it can run and
// the literal it adds. A comparison with nil reads the other side's nilness.
func (resolver *mapDependencyInvocations) condition(summary *mapSummary, cond ssa.Value, want bool) (bool, *mapGuardTerm) {
	switch value := cond.(type) {
	case *ssa.Const:
		if value.Value != nil && value.Value.Kind() == constant.Bool {
			return constant.BoolVal(value.Value) == want, nil
		}
	case *ssa.UnOp:
		if value.Op == token.NOT {
			return resolver.condition(summary, value.X, !want)
		}
	case *ssa.BinOp:
		if value.Op == token.EQL || value.Op == token.NEQ {
			other := value.X
			if mapNilCallback(value.X) {
				other = value.Y
			} else if !mapNilCallback(value.Y) {
				return true, nil
			}
			isNil := want == (value.Op == token.EQL)
			return resolver.branch(resolver.factsOf(summary, other), true, isNil)
		}
		return true, nil
	}
	return resolver.branch(resolver.factsOf(summary, cond), false, want)
}

// holds evaluates guard after the inputs it names took the facts of subst: it
// is false when a literal cannot hold, and otherwise the literals still open.
func (resolver *mapDependencyInvocations) holds(guard *mapGuard, subst func(*mapFact) []*mapFact) (bool, *mapGuard) {
	var open []*mapGuardTerm
	for _, term := range guard.list() {
		live, literal := resolver.branch(subst(term.fact), term.nilness, term.want)
		if !live {
			return false, nil
		}
		if literal != nil {
			open = append(open, literal)
		}
	}
	return true, resolver.guard(open)
}

func mapNilCallback(value ssa.Value) bool {
	literal, ok := value.(*ssa.Const)
	if !ok || !literal.IsNil() {
		return false
	}
	switch types.Unalias(literal.Type()).Underlying().(type) {
	case *types.Signature, *types.Interface, *types.Pointer, *types.Map, *types.Slice, *types.Chan:
		return true
	case *types.Basic:
		return true // unsafe.Pointer
	}
	return false // A zero struct Const is not a nil interface or function.
}

// summary returns fn's summary. A function on the stack is in a recursive
// cycle with the caller; the cycle is summarised to a fixed point once its
// first function finishes, in the manner of Tarjan's components. The caller
// is the summary whose pass reads fn, which a component's round passes need
// not leave on the stack's top.
func (resolver *mapDependencyInvocations) summary(fn *ssa.Function) *mapSummary {
	caller := resolver.evaluating
	if prior := resolver.summaries[fn]; prior != nil {
		if prior.state == 1 && caller != nil {
			caller.low = min(caller.low, prior.index)
			prior.recursive = true
		}
		resolver.trace.summaryHit(caller, prior)
		return prior
	}
	// A summary is built over tokens of globals, whatever its caller resolves,
	// and its reads are its own: none sees a value a caller's read has found
	// so far.
	resolving, reads := resolver.resolving, resolver.reads
	resolver.resolving, resolver.reads = false, nil
	defer func() { resolver.resolving, resolver.reads = resolving, reads }()
	summary := &mapSummary{
		fn: fn, state: 1, index: len(resolver.stack), low: len(resolver.stack),
		inputs: len(fn.Params) + len(fn.FreeVars), values: map[ssa.Value][]*mapFact{},
		tuples: map[ssa.Value][][]*mapFact{}, closures: map[*ssa.MakeClosure][]*mapFact{},
		storeSet: map[mapStore]bool{}, byBase: map[*mapFact][]*mapStore{}, effectSet: map[mapEffectKey]*mapEffect{},
		copies: map[mapCopyKey][]mapCopyRequest{},
		calls:  map[ssa.CallInstruction]*mapCallRecord{}, escaped: map[*mapFact]uint8{},
		returns: make([][]*mapFact, fn.Signature.Results().Len()),
	}
	resolver.summaries[fn] = summary
	resolver.stack = append(resolver.stack, summary)
	defer resolver.trace.pop(resolver.trace.summaryBegin(caller, summary))
	resolver.counts.summaries++
	for _, block := range fn.Blocks {
		resolver.counts.instructions += len(block.Instrs)
	}
	for resolver.pass(summary) {
	}
	if summary.low == summary.index {
		// A function a member's pass first summarises can join the cycle and
		// stay on the stack above it, so the members are read afresh each round.
		for changed := len(resolver.stack)-summary.index > 1 || summary.recursive; changed; {
			changed = false
			resolver.trace.componentRound(summary, len(resolver.stack)-summary.index)
			for at := summary.index; at < len(resolver.stack); at++ {
				changed = resolver.pass(resolver.stack[at]) || changed
			}
		}
		// A round's pass can read a summary older than this one that is still
		// being built. The members then depend on what that one has yet to
		// find, so they stay on the stack for its component.
		for _, member := range resolver.stack[summary.index:] {
			summary.low = min(summary.low, member.low)
		}
	}
	if summary.low == summary.index {
		members := resolver.stack[summary.index:]
		resolver.trace.finalize(summary, members)
		for _, member := range members {
			member.state = 2
			member.component = summary
			member.recursive = member.recursive || len(members) > 1
			resolver.counts.programPoints += len(member.values)
			resolver.counts.storesHeld += len(member.stores)
			resolver.counts.callsHeld += len(member.calls)
			populated := len(member.stores) > 0 || len(member.effects) > 0
			for _, facts := range member.returns {
				populated = populated || len(facts) > 0
			}
			if populated {
				resolver.counts.populated++
			}
			// The rest is needed only while the summary is built; what callers
			// apply is its returns, stores, effects, closures and call records.
			member.values, member.tuples, member.storeSet, member.effectSet, member.copies = nil, nil, nil, nil, nil
			member.guards, member.reached = nil, nil
		}
		resolver.stack = resolver.stack[:summary.index]
	} else if caller != nil {
		caller.low = min(caller.low, summary.low)
		resolver.trace.summaryNonRoot(summary)
	}
	return summary
}

// pass evaluates summary's function once and reports whether a fact grew.
func (resolver *mapDependencyInvocations) pass(summary *mapSummary) bool {
	summary.changed = false
	resolver.counts.passes++
	fn := summary.fn
	if len(fn.Blocks) == 0 {
		return false
	}
	defer resolver.trace.passEnd(summary, resolver.trace.passBegin(summary))
	evaluating := resolver.evaluating
	resolver.evaluating = summary
	defer func() { resolver.evaluating = evaluating }()
	resolver.reach(summary)
	for at, block := range fn.Blocks {
		if !summary.reached[at] {
			continue
		}
		for _, instruction := range block.Instrs {
			resolver.step(summary, instruction, summary.guards[at])
		}
	}
	resolver.escape(summary)
	return summary.changed
}

// reach finds the blocks the function can run and the guard of each: the
// literals every path to the block takes.
func (resolver *mapDependencyInvocations) reach(summary *mapSummary) {
	blocks := summary.fn.Blocks
	reached := make([]bool, len(blocks))
	guards := make([]*mapGuard, len(blocks))
	reached[0] = true
	pending := []int{0}
	// A recovered panic resumes in the recover block, which no edge reaches.
	if recovered := summary.fn.Recover; recovered != nil && !reached[recovered.Index] {
		reached[recovered.Index] = true
		pending = append(pending, recovered.Index)
	}
	arrive := func(to int, guard *mapGuard) {
		if !reached[to] {
			reached[to], guards[to] = true, guard
			pending = append(pending, to)
			return
		}
		if joined := resolver.common(guards[to], guard); joined != guards[to] {
			guards[to] = joined
			pending = append(pending, to)
		}
	}
	for len(pending) > 0 {
		at := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		block := blocks[at]
		guard := guards[at]
		if len(block.Instrs) > 0 {
			if branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok {
				for successor, want := range []bool{true, false} {
					live, literal := resolver.condition(summary, branch.Cond, want)
					if !live {
						continue
					}
					next := guard
					if literal != nil {
						next = resolver.both(guard, resolver.guard([]*mapGuardTerm{literal}))
					}
					arrive(block.Succs[successor].Index, next)
				}
				continue
			}
		}
		for _, successor := range block.Succs {
			arrive(successor.Index, guard)
		}
	}
	for at := range blocks {
		if reached[at] != (at < len(summary.reached) && summary.reached[at]) ||
			at < len(summary.guards) && guards[at] != summary.guards[at] {
			summary.changed = true
			resolver.trace.grow(summary, traceGrowReach, nil)
		}
	}
	summary.reached, summary.guards = reached, guards
}

func (resolver *mapDependencyInvocations) define(summary *mapSummary, value ssa.Value, facts []*mapFact) {
	into := summary.values[value]
	before := len(into)
	if mapUnion(&into, facts...) {
		summary.values[value] = into
		summary.changed = true
		resolver.counts.updates++
		resolver.trace.growFacts(summary, traceGrowDefine, into[before:])
	}
}

func (resolver *mapDependencyInvocations) defineTuple(summary *mapSummary, value ssa.Value, results [][]*mapFact) {
	tuple := summary.tuples[value]
	for len(tuple) < len(results) {
		tuple = append(tuple, nil)
	}
	for at, facts := range results {
		before := len(tuple[at])
		if mapUnion(&tuple[at], facts...) {
			summary.changed = true
			resolver.counts.updates++
			resolver.trace.growFacts(summary, traceGrowTuple, tuple[at][before:])
		}
	}
	summary.tuples[value] = tuple
}

// facts are what summary knows of value: its own SSA values, constants,
// functions, globals and inputs.
func (resolver *mapDependencyInvocations) factsOf(summary *mapSummary, value ssa.Value) []*mapFact {
	switch v := value.(type) {
	case *ssa.Const:
		return []*mapFact{resolver.constant(v)}
	case *ssa.Function:
		if len(v.FreeVars) == 0 {
			return []*mapFact{resolver.intern(mapFactKey{kind: mapFactFunc, fn: v})}
		}
		return []*mapFact{resolver.unknown(v.Pos(), "function value with free variables")}
	case *ssa.Global:
		return []*mapFact{resolver.intern(mapFactKey{kind: mapFactGlobal, value: v})}
	case *ssa.Parameter:
		return []*mapFact{resolver.input(summary.fn, slices.Index(summary.fn.Params, v), v.Type())}
	case *ssa.FreeVar:
		return []*mapFact{resolver.input(summary.fn, len(summary.fn.Params)+slices.Index(summary.fn.FreeVars, v), v.Type())}
	case *ssa.Builtin:
		return nil
	}
	return summary.values[value]
}

func (resolver *mapDependencyInvocations) input(fn *ssa.Function, at int, typ types.Type) *mapFact {
	if !resolver.typeHoldsCode(typ) && !mapBoolean(typ) && !mapNilable(typ) {
		return resolver.data(nil)
	}
	return resolver.intern(mapFactKey{kind: mapFactInput, fn: fn, index: at})
}

// mapNilable reports whether a value of typ can be nil.
func mapNilable(typ types.Type) bool {
	switch typ := types.Unalias(typ).Underlying().(type) {
	case *types.Pointer, *types.Chan, *types.Map, *types.Slice, *types.Signature, *types.Interface:
		return true
	case *types.Basic:
		return typ.Kind() == types.UnsafePointer || typ.Kind() == types.UntypedNil
	}
	return false
}

func mapBoolean(typ types.Type) bool {
	basic, ok := types.Unalias(typ).Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsBoolean != 0
}

func (resolver *mapDependencyInvocations) constant(value *ssa.Const) *mapFact {
	if value.Value != nil && value.Value.Kind() == constant.Bool {
		at := 0
		if constant.BoolVal(value.Value) {
			at = 1
		}
		return resolver.intern(mapFactKey{kind: mapFactBool, index: at})
	}
	// A nil of a type that can be nil is nil; the zero value of an aggregate
	// that holds code holds nil in each part.
	if value.IsNil() && (mapNilable(value.Type()) || resolver.typeHoldsCode(value.Type())) {
		return resolver.intern(mapFactKey{kind: mapFactNil})
	}
	return resolver.data(nil)
}

// step evaluates one instruction of summary's function under the guard of
// its block.
func (resolver *mapDependencyInvocations) step(summary *mapSummary, instruction ssa.Instruction, guard *mapGuard) {
	if site, ok := instruction.(ssa.CallInstruction); ok {
		results := resolver.call(summary, site, guard)
		if call, ok := site.(*ssa.Call); ok {
			if call.Type() != nil {
				if _, tuple := call.Type().(*types.Tuple); tuple {
					resolver.defineTuple(summary, call, results)
				} else if len(results) > 0 {
					resolver.define(summary, call, resolver.typed(call.Type(), results[0]))
				}
			}
		}
		return
	}
	// A read of plain data is plain data, so a store of it needs no record.
	switch instruction := instruction.(type) {
	case *ssa.Store:
		if resolver.typeHoldsCode(instruction.Val.Type()) {
			resolver.storeThrough(summary, resolver.factsOf(summary, instruction.Addr), "", resolver.factsOf(summary, instruction.Val), guard, instruction)
		}
		return
	case *ssa.MapUpdate:
		if resolver.typeHoldsCode(instruction.Value.Type()) {
			path := mapKeyPath(instruction.Key)
			resolver.storeThrough(summary, resolver.factsOf(summary, instruction.Map), path, resolver.factsOf(summary, instruction.Value), guard, instruction)
		}
		if resolver.typeHoldsCode(instruction.Key.Type()) {
			resolver.storeThrough(summary, resolver.factsOf(summary, instruction.Map), "[key]", resolver.factsOf(summary, instruction.Key), guard, instruction)
		}
		return
	case *ssa.Send:
		if resolver.typeHoldsCode(instruction.X.Type()) {
			resolver.storeThrough(summary, resolver.factsOf(summary, instruction.Chan), "[]", resolver.factsOf(summary, instruction.X), guard, instruction)
		}
		return
	case *ssa.Return:
		for at, result := range instruction.Results {
			before := 0
			if at < len(summary.returns) {
				before = len(summary.returns[at])
			}
			if at < len(summary.returns) && mapUnion(&summary.returns[at], resolver.factsOf(summary, result)...) {
				summary.changed = true
				resolver.counts.updates++
				resolver.trace.growFacts(summary, traceGrowReturn, summary.returns[at][before:])
			}
		}
		return
	}
	value, ok := instruction.(ssa.Value)
	if !ok {
		return
	}
	switch v := value.(type) {
	case *ssa.Extract:
		tuple := summary.tuples[v.Tuple]
		if v.Index < len(tuple) {
			resolver.define(summary, v, resolver.typed(v.Type(), tuple[v.Index]))
		}
		return
	case *ssa.TypeAssert:
		asserted := resolver.asserted(resolver.factsOf(summary, v.X), v.AssertedType)
		if v.CommaOk {
			resolver.defineTuple(summary, v, [][]*mapFact{resolver.typed(v.AssertedType, asserted), {resolver.data(nil)}})
		} else {
			resolver.define(summary, v, resolver.typed(v.AssertedType, asserted))
		}
		return
	case *ssa.Lookup:
		found := resolver.loadAll(summary, resolver.factsOf(summary, v.X), mapKeyPath(v.Index))
		if v.CommaOk {
			elem := v.X.Type().Underlying()
			if m, ok := elem.(*types.Map); ok {
				resolver.defineTuple(summary, v, [][]*mapFact{resolver.typed(m.Elem(), found), {resolver.data(nil)}})
			}
		} else {
			resolver.define(summary, v, resolver.typed(v.Type(), found))
		}
		return
	case *ssa.UnOp:
		if v.Op == token.ARROW {
			found := resolver.loadAll(summary, resolver.factsOf(summary, v.X), "[]")
			if v.CommaOk {
				element := types.Unalias(v.X.Type()).Underlying().(*types.Chan).Elem()
				resolver.defineTuple(summary, v, [][]*mapFact{resolver.typed(element, found), {resolver.data(nil)}})
			} else {
				resolver.define(summary, v, resolver.typed(v.Type(), found))
			}
			return
		}
	case *ssa.Next:
		iterated := resolver.factsOf(summary, v.Iter)
		if v.IsString {
			resolver.defineTuple(summary, v, [][]*mapFact{{resolver.data(nil)}, {resolver.data(nil)}, {resolver.data(nil)}})
			return
		}
		tuple := v.Type().(*types.Tuple)
		results := [][]*mapFact{{resolver.data(nil)}, nil, nil}
		results[1] = resolver.typed(tuple.At(1).Type(), resolver.loadAll(summary, iterated, "[key]"))
		results[2] = resolver.typed(tuple.At(2).Type(), resolver.loadAll(summary, iterated, "[]"))
		resolver.defineTuple(summary, v, results)
		return
	case *ssa.Select:
		tuple := v.Type().(*types.Tuple)
		results := [][]*mapFact{{resolver.data(nil)}, {resolver.data(nil)}}
		for _, state := range v.States {
			if state.Dir == types.RecvOnly {
				at := len(results)
				if at < tuple.Len() {
					results = append(results, resolver.typed(tuple.At(at).Type(), resolver.loadAll(summary, resolver.factsOf(summary, state.Chan), "[]")))
				}
			}
		}
		resolver.defineTuple(summary, v, results)
		return
	}
	if !resolver.typeHoldsCode(value.Type()) {
		// Plain data carries nothing a call reads; a boolean or a value that
		// can be nil keeps what a branch on it reads, through its phis.
		if phi, ok := value.(*ssa.Phi); ok && (mapBoolean(phi.Type()) || mapNilable(phi.Type())) {
			for _, edge := range phi.Edges {
				resolver.define(summary, phi, resolver.typed(phi.Type(), resolver.factsOf(summary, edge)))
			}
			return
		}
		resolver.define(summary, value, []*mapFact{resolver.data(nil)})
		return
	}
	resolver.define(summary, value, resolver.evaluate(summary, value))
}

// typed keeps facts as they are for a type that can hold code; a value of any
// other type is plain data, but a boolean keeps its constants and inputs.
func (resolver *mapDependencyInvocations) typed(typ types.Type, facts []*mapFact) []*mapFact {
	if typ == nil || resolver.typeHoldsCode(typ) {
		return facts
	}
	if mapBoolean(typ) || mapNilable(typ) {
		var kept []*mapFact
		for _, fact := range facts {
			switch {
			case fact.kind == mapFactBool || fact.kind == mapFactNil || fact.kind == mapFactInput || fact.kind == mapFactResult:
				mapUnion(&kept, fact)
			default:
				mapUnion(&kept, resolver.data(nil))
			}
		}
		return kept
	}
	return []*mapFact{resolver.data(nil)}
}

func (resolver *mapDependencyInvocations) evaluate(summary *mapSummary, value ssa.Value) []*mapFact {
	switch v := value.(type) {
	case *ssa.Alloc, *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
		return []*mapFact{resolver.intern(mapFactKey{kind: mapFactCell, value: v, fn: summary.fn})}
	case *ssa.MakeClosure:
		fn, _ := v.Fn.(*ssa.Function)
		var captures []*mapFactSet
		for _, binding := range v.Bindings {
			facts := resolver.factsOf(summary, binding)
			for _, fact := range facts {
				if mapHoldsClosure(fact, v) {
					return []*mapFact{resolver.unknown(v.Pos(), "closure that captures itself")}
				}
			}
			captures = append(captures, resolver.set(facts))
		}
		closure := resolver.intern(mapFactKey{kind: mapFactClosure, fn: fn, value: v, args: resolver.list(captures)})
		known := summary.closures[v]
		if mapUnion(&known, closure) {
			summary.closures[v] = known
		}
		return []*mapFact{closure}
	case *ssa.Phi:
		var facts []*mapFact
		for _, edge := range v.Edges {
			mapUnion(&facts, resolver.factsOf(summary, edge)...)
		}
		return facts
	case *ssa.MakeInterface:
		return resolver.boxed(resolver.factsOf(summary, v.X), v.X.Type())
	case *ssa.ChangeInterface:
		return resolver.factsOf(summary, v.X)
	case *ssa.ChangeType:
		return resolver.factsOf(summary, v.X)
	case *ssa.Convert:
		// unsafe.Pointer(p), for a pointer p whose target can hold code,
		// taints the location p names for the whole run (taint) and names
		// only that location; a pointer made back from it names only that
		// location too (mapFactBounded). A pointer made from any other
		// unsafe.Pointer or from a uintptr can be anything, code the call
		// graph does not show included: made into a function, a pointer to
		// one or a value called as it is, it fails at the conversion; made
		// into any other type that can hold code it is an unknown value
		// naming the conversion, which fails where it is called, stored as
		// code or handed to a body Go cannot read, and whose calls the prune
		// never drops (mapConverted).
		if mapUnsafePointer(v.Type()) {
			pointer, ok := types.Unalias(v.X.Type()).Underlying().(*types.Pointer)
			if !ok {
				return resolver.factsOf(summary, v.X)
			}
			if !resolver.typeHoldsCode(pointer.Elem()) {
				return []*mapFact{resolver.data(nil)}
			}
			var found []*mapFact
			for _, fact := range resolver.factsOf(summary, v.X) {
				if resolver.taint(summary, nil, fact, "", v) {
					summary.changed = true
					resolver.trace.grow(summary, traceGrowTaint, fact)
				}
				mapUnion(&found, resolver.located(mapFactUnsafe, fact, "", v)...)
			}
			return found
		}
		if basic, ok := types.Unalias(v.X.Type()).Underlying().(*types.Basic); ok && (basic.Kind() == types.UnsafePointer || basic.Kind() == types.Uintptr) {
			if mapCallable(v) {
				resolver.addEffect(summary, &mapEffect{kind: mapEffectUnknown, at: v, detail: "conversion of " + basic.String() + " to " + v.Type().String()})
			}
			position := v.Parent().Prog.Fset.Position(v.Pos())
			var found []*mapFact
			for _, fact := range resolver.factsOf(summary, v.X) {
				switch {
				case fact.kind == mapFactUnsafe && resolver.fits(v.Type(), fact.value):
					mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactBounded, base: fact.base, path: fact.path, value: fact.value}))
				case fact.kind == mapFactNil, fact.kind != mapFactUnsafe && mapConverted(fact):
					mapUnion(&found, fact)
				default:
					mapUnion(&found, resolver.unknown(v.Pos(), mapConversionReason+basic.String()+" at "+position.String()))
				}
			}
			return found
		}
		return resolver.factsOf(summary, v.X)
	case *ssa.MultiConvert:
		return resolver.factsOf(summary, v.X)
	case *ssa.SliceToArrayPointer:
		return resolver.factsOf(summary, v.X)
	case *ssa.Slice:
		return resolver.factsOf(summary, v.X)
	case *ssa.Range:
		return resolver.factsOf(summary, v.X)
	case *ssa.FieldAddr:
		return resolver.addresses(resolver.factsOf(summary, v.X), mapFieldName(v.X.Type(), v.Field))
	case *ssa.IndexAddr:
		facts := resolver.factsOf(summary, v.X)
		if _, constant := v.Index.(*ssa.Const); !constant {
			facts = resolver.unbound(facts, v)
		}
		return resolver.addresses(facts, "[]")
	case *ssa.Field:
		return resolver.selectAll(summary, resolver.factsOf(summary, v.X), mapFieldName(v.X.Type(), v.Field))
	case *ssa.Index:
		return resolver.selectAll(summary, resolver.factsOf(summary, v.X), "[]")
	case *ssa.UnOp:
		if v.Op == token.MUL {
			return resolver.loadAll(summary, resolver.factsOf(summary, v.X), "")
		}
	}
	return []*mapFact{resolver.unknown(value.Pos(), "value of "+fmt.Sprintf("%T", value))}
}

func mapHoldsClosure(fact *mapFact, closure *ssa.MakeClosure) bool {
	if fact.kind == mapFactClosure && fact.value == closure {
		return true
	}
	for list := fact.args; list != nil; list = list.next {
		for _, inner := range list.set.facts {
			if mapHoldsClosure(inner, closure) {
				return true
			}
		}
	}
	return false
}

func mapFieldName(typ types.Type, at int) string {
	if structure, ok := mapDereference(typ).Underlying().(*types.Struct); ok && at < structure.NumFields() {
		return structure.Field(at).Name()
	}
	return "#" + strconv.Itoa(at)
}

// mapKeyPath names the entries a map key selects: one constant key, or all.
func mapKeyPath(key ssa.Value) string {
	if literal, ok := key.(*ssa.Const); ok && literal.Value != nil {
		// A path joins its segments with dots, so the key keeps none.
		text := strings.ReplaceAll(strings.ReplaceAll(literal.Value.ExactString(), "%", "%25"), ".", "%2E")
		return "[=" + text + "]"
	}
	return "[]"
}

// boxed is what boxing facts of static type typ into an interface gives: each
// fact with its dynamic type, and a nil pointer or function a non-nil value.
func (resolver *mapDependencyInvocations) boxed(facts []*mapFact, typ types.Type) []*mapFact {
	if types.IsInterface(typ) {
		return facts
	}
	var found []*mapFact
	for _, fact := range facts {
		switch fact.kind {
		case mapFactData, mapFactBool:
			mapUnion(&found, resolver.data(typ))
		case mapFactNil:
			// A zero value boxed: a non-nil interface whose parts are nil.
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactNil, typ: typ}))
		case mapFactUnknown:
			mapUnion(&found, fact)
		default:
			key := mapFactKey{
				kind: fact.kind, fn: fact.fn, value: fact.value, site: fact.site, index: fact.index, path: fact.path,
				base: fact.base, args: fact.args, sites: fact.sites, typ: typ, pos: fact.pos,
			}
			mapUnion(&found, resolver.intern(key))
		}
	}
	return found
}

// untyped is fact without the dynamic type an interface gave it.
func (resolver *mapDependencyInvocations) untyped(fact *mapFact) *mapFact {
	if fact.typ == nil {
		return fact
	}
	if fact.kind == mapFactData {
		return resolver.data(nil)
	}
	return resolver.intern(mapFactKey{
		kind: fact.kind, fn: fact.fn, value: fact.value, site: fact.site, index: fact.index, path: fact.path,
		base: fact.base, args: fact.args, sites: fact.sites, pos: fact.pos,
	})
}

// asserted keeps the facts whose dynamic type can be asserted; a fact whose
// dynamic type is not known stays.
func (resolver *mapDependencyInvocations) asserted(facts []*mapFact, asserted types.Type) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		if fact.typ == nil {
			mapUnion(&found, fact)
			continue
		}
		if contract, ok := types.Unalias(asserted).Underlying().(*types.Interface); ok {
			if types.Implements(fact.typ, contract) {
				mapUnion(&found, fact)
			}
			continue
		}
		if types.Identical(fact.typ, asserted) {
			mapUnion(&found, resolver.untyped(fact))
		}
	}
	return found
}

func mapJoinPath(path, segment string) string {
	if path == "" {
		return segment
	}
	if segment == "" {
		return path
	}
	return path + "." + segment
}

// mapJoinOnce joins segment to path, and reports false where the joined path
// would hold one segment twice. A path that repeats a segment walks round a
// recursive type, as a loop over a linked list does (p = &(*p).next); each
// pass would add one more segment, so such an address, selection or read is
// unknown, as a memory token that reads its own path is. Paths therefore hold
// distinct segments only, and the set of them is finite.
func mapJoinOnce(path, segment string) (string, bool) {
	joined := mapJoinPath(path, segment)
	seen := map[string]bool{}
	for _, part := range mapSegments(joined) {
		if seen[part] {
			return "", false
		}
		seen[part] = true
	}
	return joined, true
}

// addresses are the addresses of segment inside the objects facts point to.
func (resolver *mapDependencyInvocations) addresses(facts []*mapFact, segment string) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		fact = resolver.untyped(fact)
		switch fact.kind {
		case mapFactNil:
		case mapFactData:
			mapUnion(&found, fact)
		case mapFactUnknown, mapFactTainted:
			mapUnion(&found, fact)
		case mapFactBounded:
			joined, ok := mapJoinOnce(fact.path, segment)
			if !ok {
				mapUnion(&found, resolver.unknown(token.NoPos, mapConversionReason+"unsafe.Pointer of a path that repeats a field"))
				continue
			}
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactBounded, base: fact.base, path: joined, value: fact.value}))
		case mapFactAddress:
			joined, ok := mapJoinOnce(fact.path, segment)
			if !ok {
				mapUnion(&found, resolver.unknown(token.NoPos, "address that repeats a field"))
				continue
			}
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactAddress, base: fact.base, path: joined}))
		case mapFactFunc, mapFactClosure, mapFactBool:
			mapUnion(&found, resolver.unknown(token.NoPos, "address inside a function value"))
		default:
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactAddress, base: fact, path: segment}))
		}
	}
	return found
}

// loadAll reads path through the pointers or addresses facts name.
func (resolver *mapDependencyInvocations) loadAll(summary *mapSummary, facts []*mapFact, path string) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		fact = resolver.untyped(fact)
		switch fact.kind {
		case mapFactNil:
		case mapFactData:
			mapUnion(&found, fact)
		case mapFactUnknown, mapFactTainted:
			mapUnion(&found, fact)
		case mapFactBounded:
			// A read through a pointer that names only a tainted location.
			joined, ok := mapJoinOnce(fact.path, path)
			if !ok {
				mapUnion(&found, resolver.unknown(token.NoPos, mapConversionReason+"unsafe.Pointer of a path that repeats a field"))
				continue
			}
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactTainted, base: fact.base, path: joined, value: fact.value}))
		case mapFactAddress:
			joined, ok := mapJoinOnce(fact.path, path)
			if !ok {
				mapUnion(&found, resolver.unknown(token.NoPos, "read that repeats a field"))
				continue
			}
			mapUnion(&found, resolver.loadAt(summary, fact.base, joined)...)
		case mapFactFunc, mapFactClosure, mapFactBool:
			mapUnion(&found, resolver.unknown(token.NoPos, "load through a function value"))
		default:
			mapUnion(&found, resolver.loadAt(summary, fact, path)...)
		}
	}
	return found
}

// selectAll selects segment inside the values facts name.
func (resolver *mapDependencyInvocations) selectAll(summary *mapSummary, facts []*mapFact, segment string) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		fact = resolver.untyped(fact)
		switch fact.kind {
		case mapFactLoad, mapFactSelect:
			joined, ok := mapJoinOnce(fact.path, segment)
			switch {
			case !ok:
				mapUnion(&found, resolver.unknown(token.NoPos, "selection that repeats a field"))
			case fact.kind == mapFactLoad:
				mapUnion(&found, resolver.loadAt(summary, fact.base, joined)...)
			default:
				mapUnion(&found, resolver.selection(fact.base, joined))
			}
		case mapFactInput, mapFactResult:
			mapUnion(&found, resolver.selection(fact, segment))
		default:
			// A component of a function, pointer, nil or data value read
			// through unsafe conversion is that value itself.
			mapUnion(&found, fact)
		}
	}
	return found
}

func (resolver *mapDependencyInvocations) selection(base *mapFact, path string) *mapFact {
	return resolver.intern(mapFactKey{kind: mapFactSelect, base: base, path: path})
}

// loadToken is the value at path in the object base points to, which a caller
// that knows base resolves. A token whose base already reads the same path
// would grow with each pass round a loop, so it is unknown.
func (resolver *mapDependencyInvocations) loadToken(base *mapFact, path string) *mapFact {
	for inner := base; inner != nil; inner = inner.base {
		if inner.kind == mapFactLoad && inner.path == path {
			return resolver.unknown(token.NoPos, "memory path that reads itself")
		}
	}
	return resolver.intern(mapFactKey{kind: mapFactLoad, base: base, path: path})
}

func mapSegments(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, ".")
}

func mapSegmentMatch(stored, read string) bool {
	if stored == read {
		return true
	}
	if stored == "[key]" || read == "[key]" {
		return false
	}
	return stored == "[]" && strings.HasPrefix(read, "[") || read == "[]" && strings.HasPrefix(stored, "[")
}

// mapPathMatch compares a stored path with a read one: covered when the store
// holds the whole read path (rest is what to select inside the stored value),
// partial when it stores a part of the value read. It walks both paths segment
// by segment as mapSegments splits them, an empty path having no segment and
// any other one segment more than its dots, without allocating: rest is the
// part of read after the segments the stored path matched.
func mapPathMatch(stored, read string) (covered bool, rest string, partial bool) {
	if stored == "" {
		return true, read, false
	}
	if read == "" {
		return false, "", true
	}
	for {
		storedSegment, storedRest, storedMore := strings.Cut(stored, ".")
		readSegment, readRest, readMore := strings.Cut(read, ".")
		if !mapSegmentMatch(storedSegment, readSegment) {
			return false, "", false
		}
		switch {
		case !storedMore && readMore:
			return true, readRest, false
		case !storedMore:
			return true, "", false
		case !readMore:
			return false, "", true
		}
		stored, read = storedRest, readRest
	}
}

// contents are the values stores put at path of base's object. The probe's
// counts (read) are integer additions; only a selectAll is timed.
func (resolver *mapDependencyInvocations) contents(summary *mapSummary, base *mapFact, path string) ([]*mapFact, bool) {
	read := resolver.trace.contentsBegin(summary, base, path, len(summary.byBase[base]))
	defer resolver.trace.pop(read.depth)
	var found []*mapFact
	partial := false
	for _, stored := range summary.byBase[base] {
		covered, rest, part := mapPathMatch(stored.path, path)
		if part {
			partial = true
			read.partial++
		}
		if !covered {
			continue
		}
		before := len(found)
		if rest == "" {
			read.covered++
			read.compared += int64(before)
			mapUnion(&found, stored.value)
		} else {
			read.selected++
			began := resolver.trace.now()
			values := resolver.selectAll(summary, []*mapFact{stored.value}, rest)
			read.selectNanos += resolver.trace.now() - began
			read.compared += int64(before * len(values))
			mapUnion(&found, values...)
		}
		read.inserted += int64(len(found) - before)
	}
	resolver.trace.contentsEnd(read)
	return found, partial
}

// mapLoadScope holds the reads one outermost read makes, each with what it
// has found so far and the round it last read in. cycle is set when a read
// got a value still being found, changed when a read found more.
type mapLoadScope struct {
	states         map[mapLoadKey]*mapLoadState
	round          int
	cycle, changed bool
}

type mapLoadState struct {
	facts []*mapFact
	round int
	// tentative is set when the read used a value still being found.
	tentative bool
}

// loadAt reads path in the object base points to, in summary's heap: what
// loadAtMemory finds, and a tainted value where a conversion took
// unsafe.Pointer of that location or a part of it. A read can re-enter
// itself, whether its value flows back unchanged or through a global's
// contents, a lift or a store through a global. The re-entering read gets
// what the outer one has found so far, and the outermost read evaluates every
// read it reached again, round after round, until none finds more: the least
// fixed point. No cut is an answer, and no value one fed is kept (loadCuts).
func (resolver *mapDependencyInvocations) loadAt(summary *mapSummary, base *mapFact, path string) []*mapFact {
	key := mapLoadKey{summary, resolver.untyped(base), path}
	if resolver.reads != nil {
		return resolver.read(key)
	}
	var scope *mapLoadScope
	if last := len(resolver.readPool) - 1; last >= 0 {
		scope, resolver.readPool = resolver.readPool[last], resolver.readPool[:last]
	} else {
		scope = &mapLoadScope{states: map[mapLoadKey]*mapLoadState{}}
	}
	scope.round = 1
	resolver.reads = scope
	defer func() {
		resolver.reads = nil
		clear(scope.states)
		scope.cycle, scope.changed = false, false
		resolver.readPool = append(resolver.readPool, scope)
	}()
	found := resolver.read(key)
	for scope.cycle && scope.changed {
		scope.cycle, scope.changed = false, false
		scope.round++
		for pending := range scope.states {
			resolver.read(pending)
		}
		found = scope.states[key].facts
	}
	return slices.Clip(found)
}

// read evaluates key once in the current round of the outermost read.
func (resolver *mapDependencyInvocations) read(key mapLoadKey) []*mapFact {
	scope := resolver.reads
	state := scope.states[key]
	if state == nil {
		state = &mapLoadState{}
		scope.states[key] = state
	}
	if resolver.loading[key] {
		resolver.trace.loadCut(key)
		scope.cycle = true
		resolver.loadCuts++
		return slices.Clip(state.facts)
	}
	if state.round == scope.round {
		if state.tentative {
			resolver.loadCuts++
		}
		return slices.Clip(state.facts)
	}
	resolver.loading[key] = true
	defer delete(resolver.loading, key)
	defer resolver.trace.pop(resolver.trace.loadBegin(key, len(resolver.loading)))
	cuts := resolver.loadCuts
	resolver.noteReader(key.base, key.summary)
	found := resolver.loadAtMemory(key.summary, key.base, key.path)
	for _, entry := range resolver.taints[key.base] {
		if covered, _, partial := mapPathMatch(entry.path, key.path); covered || partial {
			mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactTainted, base: key.base, path: key.path, value: entry.source}))
		}
	}
	state.round, state.tentative = scope.round, resolver.loadCuts != cuts
	if mapUnion(&state.facts, found...) {
		scope.changed = true
	}
	return slices.Clip(state.facts)
}

// loadAtMemory reads path in the object base points to, from its stores. A
// cell the function made and keeps gives exactly its stores and its zero
// value; a cell that escapes, or an object a caller supplies, also gives a
// token its caller resolves.
func (resolver *mapDependencyInvocations) loadAtMemory(summary *mapSummary, base *mapFact, path string) []*mapFact {
	base = resolver.untyped(base)
	switch base.kind {
	case mapFactGlobal:
		// While summaries are built a global is read as a token: what every
		// function stores into it is known only once their summaries are.
		if !resolver.resolving {
			return []*mapFact{resolver.loadToken(base, path)}
		}
		return resolver.globalContents(base, path)
	case mapFactCell:
		if maker, ok := base.value.(*ssa.MakeMap); ok && !mapLocalMap(maker) {
			return []*mapFact{resolver.unknown(maker.Pos(), "map that escapes the function that makes it")}
		}
		owner := resolver.summaries[base.fn]
		if base.fn == summary.fn {
			owner = summary
		}
		if owner == nil {
			return []*mapFact{resolver.unknown(token.NoPos, "cell with no summary")}
		}
		found, partial := resolver.contents(owner, base, path)
		if owner != summary {
			// A cell another function made, reached through a global: its
			// values are in that function's terms.
			var lifted []*mapFact
			for _, value := range found {
				mapUnion(&lifted, resolver.globalValue(owner, value)...)
			}
			found = lifted
		}
		// Once every function that uses the global holding the cell is
		// summarised, the stores they make through its token are read too.
		if resolver.resolving && owner.escaped[base]&mapEscapeGlobal != 0 {
			stores := resolver.storesThroughGlobals(base)
			if fn := resolver.leaked[base]; fn != nil {
				mapUnion(&found, resolver.unknown(token.NoPos, "cell a global holds, whose value leaves "+fn.String()))
			}
			for _, held := range stores {
				covered, rest, part := mapPathMatch(held.path, path)
				partial = partial || part
				if !covered {
					continue
				}
				values := []*mapFact{held.store.value}
				if rest != "" {
					values = resolver.selectAll(held.summary, values, rest)
				}
				for _, value := range values {
					mapUnion(&found, resolver.globalValue(held.summary, value)...)
				}
			}
		}
		mapUnion(&found, resolver.intern(mapFactKey{kind: mapFactNil}))
		switch {
		case owner == summary:
			if partial || owner.escaped[base]&mapEscapeOther != 0 || owner.escaped[base] != 0 && !resolver.resolving {
				mapUnion(&found, resolver.loadToken(base, path))
			}
		case owner.escaped[base]&mapEscapeOther != 0:
			mapUnion(&found, resolver.unknown(token.NoPos, "cell that escapes the function that makes it"))
		case partial:
			mapUnion(&found, resolver.unknown(token.NoPos, "part of a cell another function made"))
		}
		return found
	}
	found, _ := resolver.contents(summary, base, path)
	mapUnion(&found, resolver.loadToken(base, path))
	return found
}

// mapLocalMap reports whether every use of a map is in the function that makes
// it, or a store into a global: then its updates are all its contents.
func mapLocalMap(maker *ssa.MakeMap) bool {
	for _, use := range *maker.Referrers() {
		switch use := use.(type) {
		case *ssa.MapUpdate, *ssa.Lookup, *ssa.Range, *ssa.DebugRef:
		case *ssa.Store:
			if _, global := use.Addr.(*ssa.Global); !global || use.Val != maker {
				return false
			}
		case *ssa.Call:
			builtin, ok := use.Call.Value.(*ssa.Builtin)
			if !ok || builtin.Name() != "len" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// storeThrough stores values at path through the pointers or addresses in
// addresses; at is the store, or the call that makes it. A store through nil
// panics. A store into memory no fact names, of a value that can hold code, is
// an unknown fact: what reads that memory may call what was stored, so the
// summary keeps it as a failure at the store. A store of plain data needs no
// record: a read of plain data is plain data, which holds no callable, and no
// branch is decided by it, so it can change no write the inventory holds.
func (resolver *mapDependencyInvocations) storeThrough(summary *mapSummary, addresses []*mapFact, path string, values []*mapFact, guard *mapGuard, at ssa.Instruction) {
	unknownStore := func(detail string) {
		if mapCanHoldCode(values) {
			resolver.addEffect(summary, &mapEffect{kind: mapEffectUnknown, at: at, guard: guard, detail: detail})
		}
	}
	for _, address := range addresses {
		address = resolver.untyped(address)
		switch address.kind {
		case mapFactNil:
		case mapFactBounded:
			// address names only the location unsafe.Pointer(p) tainted,
			// for that one unsafe source, whose every read is unknown and
			// fails at its use; the store needs no failure. It is kept there,
			// for reads through bounded pointers and handoffs.
			joined, ok := mapJoinOnce(address.path, path)
			if !ok {
				unknownStore("store into memory no fact names (a path that repeats a field)")
				continue
			}
			resolver.addStores(summary, address.base, joined, values, guard)
		case mapFactData, mapFactUnknown, mapFactFunc, mapFactClosure, mapFactBool, mapFactTainted, mapFactUnsafe:
			detail := "store into memory no fact names"
			if reason := mapUnsafeDetail(address); reason != "" {
				detail += " (" + reason + ")"
			}
			unknownStore(detail)
		case mapFactAddress:
			joined, ok := mapJoinOnce(address.path, path)
			if !ok {
				unknownStore("store into memory no fact names (a path that repeats a field)")
				continue
			}
			resolver.addStores(summary, address.base, joined, values, guard)
		default:
			resolver.addStores(summary, address, path, values, guard)
		}
	}
}

// mapCopyKey selects a summary's completed copy requests that may equal one:
// a hash of its sorted base and value ids, and its exact path, guard and
// site. A hash selects candidates only; copyStores compares the ids.
type mapCopyKey struct {
	hash  uint64
	path  string
	guard *mapGuard
	site  ssa.CallInstruction
}

// mapCopyRequest is a completed copy request's ids, at their full width: its
// sorted base ids, then its sorted value ids, bases of them base ids.
type mapCopyRequest struct {
	ids   []int
	bases int
}

// copyStores is the storeThrough of a callee store applyOnce copies into
// summary, skipped when summary already completed one with the same bases
// and values, as sets, the same path, guard and site. That storeThrough added
// every store and effect the request makes, the sets only grow, and
// storeThrough changes nothing for what they already hold, so the repeat
// would change nothing. A request is recorded only once its storeThrough
// returned. The ids are sorted in a scratch buffer, never in bases or values,
// so a repeat allocates nothing.
func (resolver *mapDependencyInvocations) copyStores(summary *mapSummary, bases []*mapFact, path string, values []*mapFact, guard *mapGuard, site ssa.CallInstruction) {
	if summary.copies == nil {
		resolver.storeThrough(summary, bases, path, values, guard, site)
		return
	}
	ids := resolver.copyIDs[:0]
	for _, base := range bases {
		ids = append(ids, base.id)
	}
	slices.Sort(ids)
	for _, value := range values {
		ids = append(ids, value.id)
	}
	slices.Sort(ids[len(bases):])
	resolver.copyIDs = ids
	key := mapCopyKey{hash: mapCopyHash(ids, len(bases)), path: path, guard: guard, site: site}
	for _, prior := range summary.copies[key] {
		if prior.bases == len(bases) && slices.Equal(prior.ids, ids) {
			resolver.counts.copiesSkipped++
			return
		}
	}
	request := mapCopyRequest{ids: slices.Clone(ids), bases: len(bases)}
	resolver.storeThrough(summary, bases, path, values, guard, site)
	summary.copies[key] = append(summary.copies[key], request)
}

// mapCopyHash mixes the number of base ids and every id, in order, FNV-1a
// style, one 64-bit id at a time. It may collide; it only selects candidates.
func mapCopyHash(ids []int, bases int) uint64 {
	hash := uint64(14695981039346656037) ^ uint64(bases)
	hash *= 1099511628211
	for _, id := range ids {
		hash ^= uint64(id)
		hash *= 1099511628211
	}
	return hash
}

// mapCanHoldCode reports whether any of facts can be or hold a callable: all
// but untyped nil, booleans and plain data. An interface boxed with a type
// holds that type's methods, which run on a nil receiver too.
func mapCanHoldCode(facts []*mapFact) bool {
	for _, fact := range facts {
		switch {
		case fact.kind == mapFactNil && fact.typ == nil, fact.kind == mapFactBool:
		case fact.kind == mapFactData && fact.typ == nil:
		default:
			return true
		}
	}
	return false
}

// reportStores fails on each unknown fact fn's own instructions meet outside
// any call, such as a store into memory no fact names: no root call holds it.
func (resolver *mapDependencyInvocations) reportStores(fn *ssa.Function) {
	summary := resolver.summaries[fn]
	if summary == nil {
		summary = resolver.summary(fn)
	}
	for _, effect := range summary.effects {
		if effect.kind == mapEffectUnknown && effect.at != nil && effect.at.Parent() == fn {
			if _, call := effect.at.(ssa.CallInstruction); !call {
				resolver.fail(effect.at, effect.at, effect.detail)
			}
		}
	}
}

func (resolver *mapDependencyInvocations) addStores(summary *mapSummary, base *mapFact, path string, values []*mapFact, guard *mapGuard) {
	resolver.trace.storeLookups(len(values))
	throughGlobal := mapThroughGlobal(base)
	for _, value := range values {
		// key stays a value for the lookup; only a new store is allocated,
		// and that one pointer is what stores, byBase and globalStores hold.
		key := mapStore{base: base, path: path, value: value, guard: guard}
		if summary.storeSet[key] {
			continue
		}
		summary.storeSet[key] = true
		held := new(mapStore)
		*held = key
		summary.stores = append(summary.stores, held)
		summary.byBase[base] = append(summary.byBase[base], held)
		if throughGlobal {
			resolver.globalStores = append(resolver.globalStores, mapGlobalStore{summary: summary, store: held, path: path})
			if !resolver.copying {
				resolver.lateFact(summary.fn)
			}
		}
		summary.changed = true
		resolver.counts.updates++
		resolver.trace.grow(summary, traceGrowStore, value)
		resolver.trace.storeNew(summary, base, path, value)
	}
}

// mapGlobalStore is a store a function makes through what a global holds,
// with the path it stores at inside the cell that the global's token names.
type mapGlobalStore struct {
	summary *mapSummary
	store   *mapStore
	path    string
}

// mapGlobalLeak is an external effect of summary that hands a body Go cannot
// read a value a global holds, which that body may store into.
type mapGlobalLeak struct {
	summary *mapSummary
	effect  *mapEffect
}

// lateFact records that fn's summary added a store through a global, or an
// escape of what one holds, after the global fixed point was published: a
// result kept since may have missed it. fn is summarised before the next
// sweep's fixed point (prepareGlobals), and the sweep runs again.
func (resolver *mapDependencyInvocations) lateFact(fn *ssa.Function) {
	if !resolver.everyGlobalUser {
		return
	}
	resolver.trace.lateFact(fn)
	resolver.late[fn] = true
	resolver.stale = true
}

// publishGlobals brings what globals hold, and what is stored through them,
// to its fixed point before any root, proof or initializer reads it.
func (resolver *mapDependencyInvocations) publishGlobals() {
	if resolver.everyGlobalUser {
		return
	}
	resolving, reads := resolver.resolving, resolver.reads
	resolver.resolving, resolver.reads = true, nil
	resolver.storesThroughGlobals(nil)
	resolver.resolving, resolver.reads = resolving, reads
}

// prepareGlobals summarises, in its own terms, each function whose summary
// can tell what a global that can hold code holds or what is stored through
// it: each address user of such a global; each function a sweep found too
// late; and each reader of such a global whose stored values can expose
// memory that holds code (exposes). A reader of any other global is skipped:
// through the values its address users store there, it can store no code.
// Each summary is built before what any global holds is read.
func (resolver *mapDependencyInvocations) prepareGlobals() {
	if resolver.globalUsersReady || resolver.preparing {
		return
	}
	resolver.preparing = true
	resolving := resolver.resolving
	resolver.resolving = false
	defer func() { resolver.preparing, resolver.resolving = false, resolving }()
	resolver.trace.eagerBegin()
	defer resolver.trace.eagerEnd()
	for fn := range resolver.late {
		resolver.summary(fn)
	}
	for global, users := range resolver.globalUses {
		if resolver.typeHoldsCode(global.Type()) {
			for _, fn := range users {
				resolver.summary(fn)
			}
		}
	}
	// A reader's summary can taint a cell or a global a proof read; the
	// proofs are then made again.
	done := map[*ssa.Global]bool{}
	for invalid := true; invalid; {
		resolver.readersInvalid = false
		for global, readers := range resolver.globalReaders {
			if done[global] || !resolver.typeHoldsCode(global.Type()) {
				continue
			}
			var bases []*mapFact
			if !resolver.exposes(global, map[*ssa.Global]bool{}, &bases) {
				for _, base := range bases {
					resolver.readersSkipped[base] = true
				}
				resolver.trace.readersSkipped(global, len(readers))
				continue
			}
			done[global] = true
			resolver.trace.eagerGlobal(global, len(readers))
			for _, fn := range readers {
				begun := resolver.trace.eagerUser(global, fn)
				resolver.summary(fn)
				resolver.trace.eagerUserDone(global, fn, begun)
			}
		}
		invalid = resolver.readersInvalid
	}
	resolver.globalUsersReady = true
}

// exposes reports whether a reader of global could store code through what
// it holds. Only the complete stores of its address users can prove it could
// not: every value stored into it at any path is nil, a boolean, plain data
// or a cell whose type cannot hold code, or a value read whole from another
// global so proved; none is boxed with a method that can have an effect or
// whose signature can hold code; the global's address leaves no user, even
// through another global; and no conversion took unsafe.Pointer of it or of
// those cells. Any other value exposes it, a function or a closure among
// them: a call of either can return, or reach through what it captures,
// memory that holds code. So do the values a caller supplies or a read or a
// call gives, and unknown and unsafe-derived ones. bases collects the global
// and the cells a proof read.
func (resolver *mapDependencyInvocations) exposes(global *ssa.Global, active map[*ssa.Global]bool, bases *[]*mapFact) bool {
	if active[global] {
		return false // A cycle of copies holds what the rest of it stores.
	}
	active[global] = true
	base := resolver.intern(mapFactKey{kind: mapFactGlobal, value: global})
	*bases = append(*bases, base)
	if len(resolver.taints[base]) != 0 {
		return true
	}
	for _, fn := range resolver.globalUses[global] {
		user := resolver.summaries[fn]
		if user == nil || user.state != 2 || user.escaped[base] != 0 {
			return true
		}
		for _, stored := range user.byBase[base] {
			fact := stored.value
			if fact.typ != nil && resolver.methodsExpose(fact.typ) {
				return true
			}
			switch fact = resolver.untyped(fact); {
			case fact.kind == mapFactNil, fact.kind == mapFactBool, fact.kind == mapFactData:
			case fact.kind == mapFactCell:
				*bases = append(*bases, fact)
				if len(resolver.taints[fact]) != 0 || resolver.typeHoldsCode(fact.value.Type()) {
					return true
				}
			case fact.kind == mapFactLoad && fact.path == "" && fact.base.kind == mapFactGlobal:
				if resolver.exposes(fact.base.value.(*ssa.Global), active, bases) {
					return true
				}
			default:
				return true
			}
		}
	}
	return false
}

// methodsExpose reports whether a value boxed with typ has a method that may
// have an effect, store code or take or give a value that can hold code.
func (resolver *mapDependencyInvocations) methodsExpose(typ types.Type) bool {
	methods := resolver.program.MethodSets.MethodSet(typ)
	for at := range methods.Len() {
		fn := resolver.methodValue(methods.At(at))
		if fn == nil || resolver.relevant[fn] || resolver.mutating[fn] || resolver.signatureHoldsCode(fn) {
			return true
		}
	}
	return false
}

// storesThroughGlobals are the stores into cell that functions make through
// the tokens of globals. Each store's base is read, and each leak's value, to
// a fixed point: a new store or escape can change what another base reads,
// so all are read again until none adds one. A read inside that fixed point
// that needs this index again gets what it holds so far and is read again
// with the rest. Only at the outermost call is the fixed point published.
func (resolver *mapDependencyInvocations) storesThroughGlobals(cell *mapFact) []mapGlobalStore {
	defer resolver.trace.pop(resolver.trace.throughGlobals(cell))
	resolver.prepareGlobals()
	if resolver.foreignBusy {
		resolver.loadCuts++
		if resolver.reads != nil {
			resolver.reads.cycle = true
		}
		return resolver.foreign[cell]
	}
	if !resolver.foreignDirty && resolver.globalStoresRead == len(resolver.globalStores) && resolver.leaksRead == len(resolver.leaks) {
		if resolver.reads == nil && resolver.globalUsersReady {
			resolver.everyGlobalUser = true
		}
		return resolver.foreign[cell]
	}
	reads := resolver.reads
	resolver.foreignBusy, resolver.reads = true, nil
	defer func() { resolver.foreignBusy, resolver.reads = false, reads }()
	for resolver.foreignDirty || resolver.globalStoresRead < len(resolver.globalStores) || resolver.leaksRead < len(resolver.leaks) {
		stores, leaks := resolver.globalStoresRead, resolver.leaksRead
		if resolver.foreignDirty {
			stores, leaks = 0, 0
		}
		resolver.foreignDirty = false
		for ; stores < len(resolver.globalStores); stores++ {
			pending := resolver.globalStores[stores]
			resolver.trace.pendingStore()
			for _, target := range resolver.identity(pending.summary).of(pending.store.base) {
				target = resolver.untyped(target)
				path := pending.store.path
				if target.kind == mapFactAddress {
					path = mapJoinPath(target.path, path)
					target = resolver.untyped(target.base)
				}
				held := mapGlobalStore{summary: pending.summary, store: pending.store, path: path}
				if target.kind == mapFactCell && !slices.Contains(resolver.foreign[target], held) {
					resolver.foreign[target] = append(resolver.foreign[target], held)
					resolver.foreignDirty = true
				}
			}
		}
		resolver.globalStoresRead = stores
		// A global's value handed to a body Go cannot read can be stored
		// into by it, past what any summary shows. A value the function
		// returns, passes to a call its callers resolve or stores into a
		// caller's memory is applied at those callers, whose stores the index
		// holds.
		for ; leaks < len(resolver.leaks); leaks++ {
			leak := resolver.leaks[leaks]
			reread := resolver.identity(leak.summary)
			for fact := leak.effect.callee; fact != nil; fact = fact.base {
				if !mapLeaks(fact) {
					continue
				}
				for _, held := range reread.of(fact) {
					if held = resolver.untyped(held); held.kind == mapFactCell && resolver.leaked[held] == nil {
						resolver.leaked[held] = leak.summary.fn
						resolver.foreignDirty = true
					}
				}
			}
		}
		resolver.leaksRead = leaks
	}
	if reads == nil && resolver.globalUsersReady {
		resolver.everyGlobalUser = true
	}
	return resolver.foreign[cell]
}

// mapLeaks reports whether fact is a value read through a global, which an
// external effect hands on: not one a caller supplies.
func mapLeaks(fact *mapFact) bool {
	return mapSymbolic(fact) && fact.kind != mapFactInput && mapNamesGlobal(fact) && !mapNamesInput(fact)
}

// escape finds the facts that leave the function: what it returns, what it
// stores through a caller's or a global's memory, what a call it cannot
// resolve receives, and what any of those reach.
func (resolver *mapDependencyInvocations) escape(summary *mapSummary) {
	escaped := map[*mapFact]uint8{}
	var pending []*mapFact
	mark := func(fact *mapFact, how uint8) {
		if fact == nil || escaped[fact]&how == how {
			return
		}
		escaped[fact] |= how
		pending = append(pending, fact)
	}
	for _, facts := range summary.returns {
		for _, fact := range facts {
			mark(fact, mapEscapeOther)
		}
	}
	for _, effect := range summary.effects {
		if effect.kind == mapEffectTaint {
			continue // A taint names a location; nothing leaves through it.
		}
		mark(effect.callee, mapEscapeOther)
		for list := effect.args; list != nil; list = list.next {
			for _, fact := range list.set.facts {
				mark(fact, mapEscapeOther)
			}
		}
	}
	roots := func() {
		for _, stored := range summary.stores {
			switch base := resolver.untyped(stored.base); {
			case base.kind == mapFactGlobal:
				mark(stored.value, mapEscapeGlobal)
			case base.kind == mapFactCell && base.fn != summary.fn:
				mark(stored.value, mapEscapeGlobal)
			case base.kind == mapFactCell:
				if how := escaped[base]; how != 0 {
					mark(stored.value, how)
				}
			default:
				mark(stored.value, mapEscapeOther)
			}
		}
	}
	roots()
	for len(pending) > 0 {
		for len(pending) > 0 {
			fact := resolver.untyped(pending[len(pending)-1])
			how := escaped[pending[len(pending)-1]]
			pending = pending[:len(pending)-1]
			mark(fact, how)
			// A value read from a global leaves, not the global's address.
			if fact.base != nil && (fact.base.kind != mapFactGlobal || fact.kind == mapFactAddress || fact.kind == mapFactUnsafe || fact.kind == mapFactBounded) {
				mark(fact.base, how)
			}
			for list := fact.args; list != nil; list = list.next {
				for _, inner := range list.set.facts {
					mark(inner, how)
				}
			}
		}
		roots()
	}
	for fact, how := range escaped {
		if summary.escaped[fact]|how != summary.escaped[fact] {
			summary.escaped[fact] |= how
			summary.changed = true
			resolver.trace.grow(summary, traceGrowEscape, fact)
		}
	}
}

// globalContents are the values every address user of global stores at path,
// its zero value, and an unknown fact where the global's address leaves what
// those functions show; a reader stores nothing into it. A global read again
// while it is read gives nothing yet, and the outermost read evaluates that
// read again (loadAt). A result that used a value still being found is not
// kept, nor one read before the global fixed point is published.
func (resolver *mapDependencyInvocations) globalContents(base *mapFact, path string) []*mapFact {
	global := base.value.(*ssa.Global)
	key := mapGlobalKey{global, path}
	if known := resolver.globals[key]; known != nil {
		resolver.trace.globalHit()
		return known.facts
	}
	if resolver.globalActive[key] {
		resolver.trace.globalCut(global, path)
		resolver.loadCuts++
		if resolver.reads != nil {
			resolver.reads.cycle = true
		}
		return nil
	}
	resolver.globalActive[key] = true
	defer delete(resolver.globalActive, key)
	defer resolver.trace.pop(resolver.trace.globalBegin(global, path, len(resolver.globalUses[global])))
	cuts := resolver.loadCuts
	found := []*mapFact{resolver.intern(mapFactKey{kind: mapFactNil})}
	for _, fn := range resolver.globalUses[global] {
		user := resolver.summary(fn)
		if user.state != 2 {
			mapUnion(&found, resolver.unknown(global.Pos(), "global read while "+fn.String()+" is summarised"))
		}
		if user.escaped[base]&mapEscapeOther != 0 {
			mapUnion(&found, resolver.unknown(global.Pos(), "global whose address leaves "+fn.String()))
		}
		values, partial := resolver.contents(user, base, path)
		if partial {
			mapUnion(&found, resolver.loadToken(base, path))
		}
		for _, value := range values {
			mapUnion(&found, resolver.globalValue(user, value)...)
		}
	}
	if resolver.everyGlobalUser && !resolver.foreignBusy && resolver.loadCuts == cuts {
		resolver.globals[key] = &mapGlobalContents{facts: found}
	} else {
		resolver.trace.globalUncached(global, path)
	}
	return found
}

// globalValue is value, which summary stores into memory a global reaches,
// with its inputs lifted to what callers and closures supply and, while roots
// are resolved, read again in summary's terms: a value read from a global, or
// captured from one by a closure, is what that global holds.
func (resolver *mapDependencyInvocations) globalValue(summary *mapSummary, value *mapFact) []*mapFact {
	lifted := resolver.lift(summary, value, map[*mapFact]bool{})
	if !resolver.resolving {
		return lifted
	}
	return resolver.identity(summary).all(lifted)
}

// mapNamesGlobal reports whether fact reads memory through a global.
func mapNamesGlobal(fact *mapFact) bool {
	for ; fact != nil; fact = fact.base {
		if fact.kind == mapFactGlobal {
			return true
		}
	}
	return false
}

// lift resolves a fact of fn's summary that a global holds into facts that
// name no input: an input takes what every caller of fn passes it, and a free
// variable what every closure of fn captures. The union over callers is what
// a global holds; it is not a binding of one call.
func (resolver *mapDependencyInvocations) lift(summary *mapSummary, fact *mapFact, active map[*mapFact]bool) []*mapFact {
	if !mapNamesInput(fact) && fact.kind != mapFactClosure {
		return []*mapFact{fact}
	}
	if active[fact] {
		return nil
	}
	active[fact] = true
	defer delete(active, fact)
	defer resolver.trace.pop(resolver.trace.lift(summary, fact))
	switch fact.kind {
	case mapFactInput:
	case mapFactClosure:
		var captures []*mapFactSet
		for list := fact.args; list != nil; list = list.next {
			var lifted []*mapFact
			for _, inner := range list.set.facts {
				mapUnion(&lifted, resolver.lift(summary, inner, active)...)
			}
			captures = append(captures, resolver.set(lifted))
		}
		return []*mapFact{resolver.intern(mapFactKey{kind: mapFactClosure, fn: fact.fn, value: fact.value, args: resolver.list(captures), typ: fact.typ})}
	case mapFactLoad, mapFactAddress, mapFactSelect:
		// Read the value again in the heap of the function that made each
		// object the lifted base names.
		var found []*mapFact
		for _, base := range resolver.lift(summary, fact.base, active) {
			switch {
			case fact.kind == mapFactAddress:
				mapUnion(&found, resolver.addresses([]*mapFact{base}, fact.path)...)
				continue
			case fact.kind == mapFactSelect:
				mapUnion(&found, resolver.selectAll(summary, []*mapFact{base}, fact.path)...)
				continue
			}
			owner := summary
			if base.kind == mapFactCell && resolver.summaries[base.fn] != nil {
				owner = resolver.summaries[base.fn]
			}
			for _, value := range resolver.loadAll(owner, []*mapFact{base}, fact.path) {
				if value.kind == mapFactLoad && value.base == base {
					mapUnion(&found, resolver.unknown(token.NoPos, "global value read through a cell that escapes"))
					continue
				}
				mapUnion(&found, resolver.lift(owner, value, active)...)
			}
		}
		return found
	case mapFactUnsafe, mapFactBounded, mapFactTainted:
		var found []*mapFact
		for _, base := range resolver.lift(summary, fact.base, active) {
			mapUnion(&found, resolver.located(fact.kind, base, fact.path, fact.value)...)
		}
		return found
	default:
		return []*mapFact{resolver.unknown(token.NoPos, "global value a call returns through an input")}
	}
	fn := fact.fn
	var found []*mapFact
	if fact.index < len(fn.Params) {
		node := resolver.graph.Nodes[fn]
		if node == nil || len(node.In) == 0 {
			return []*mapFact{resolver.unknown(fn.Pos(), "input of a function with no caller")}
		}
		for _, edge := range node.In {
			if edge.Site == nil {
				mapUnion(&found, resolver.unknown(fn.Pos(), "input of a synthetic call"))
				continue
			}
			caller := resolver.summary(edge.Caller.Func)
			record := caller.calls[edge.Site]
			if record == nil {
				continue // The caller cannot reach the call.
			}
			sets := record.args.sets()
			if fact.index >= len(sets) {
				mapUnion(&found, resolver.unknown(fn.Pos(), "input the call does not pass"))
				continue
			}
			for _, actual := range sets[fact.index].facts {
				mapUnion(&found, resolver.lift(caller, actual, active)...)
			}
		}
		return found
	}
	captured := fact.index - len(fn.Params)
	parent := fn.Parent()
	if parent == nil {
		return []*mapFact{resolver.unknown(fn.Pos(), "free variable with no enclosing function")}
	}
	enclosing := resolver.summary(parent)
	for maker, closures := range enclosing.closures {
		if maker.Fn != fn {
			continue
		}
		for _, closure := range closures {
			sets := closure.args.sets()
			if captured < len(sets) {
				for _, inner := range sets[captured].facts {
					mapUnion(&found, resolver.lift(enclosing, inner, active)...)
				}
			}
		}
	}
	return found
}

func mapNamesInput(fact *mapFact) bool {
	for ; fact != nil; fact = fact.base {
		if fact.kind == mapFactInput {
			return true
		}
	}
	return false
}

// mapApply is one call being resolved in the terms of summary's function:
// prefix is the chain of calls from that function to the callee applied, and
// guard holds for everything the call records. A final application records
// effects and targets only; its function's stores are complete.
type mapApply struct {
	summary   *mapSummary
	final     bool
	inner     ssa.CallInstruction
	prefix    *mapSiteChain
	recursive bool
	guard     *mapGuard
	out       *mapOutcome
	results   *[][]*mapFact
}

func (out *mapOutcome) add(effect mapEffect) {
	if out.seen == nil {
		out.seen = map[mapEffectKey]*mapEffect{}
	}
	if prior := out.seen[effect.key()]; prior != nil {
		prior.merge(&effect)
		return
	}
	out.seen[effect.key()] = &effect
	out.effects = append(out.effects, &effect)
}

func (ctx *mapApply) result(at int, facts ...*mapFact) {
	for len(*ctx.results) <= at {
		*ctx.results = append(*ctx.results, nil)
	}
	mapUnion(&(*ctx.results)[at], facts...)
}

func (ctx *mapApply) effect(effect mapEffect) {
	effect.guard = ctx.resolverGuard(effect.guard)
	ctx.out.add(effect)
}

// resolverGuard is filled in by the resolver that built ctx.
func (ctx *mapApply) resolverGuard(guard *mapGuard) *mapGuard {
	if ctx.guard == nil {
		return guard
	}
	if guard == nil {
		return ctx.guard
	}
	terms := append(slices.Clone(ctx.guard.terms), guard.terms...)
	slices.SortFunc(terms, func(a, b *mapGuardTerm) int { return a.id - b.id })
	return &mapGuard{terms: slices.Compact(terms)}
}

func (resolver *mapDependencyInvocations) addEffect(summary *mapSummary, effect *mapEffect) {
	if effect.guard != nil {
		effect.guard = resolver.guard(effect.guard.terms)
	}
	if prior := summary.effectSet[effect.key()]; prior != nil {
		if prior.merge(effect) {
			summary.changed = true
			resolver.counts.updates++
			resolver.trace.grow(summary, traceGrowEffectMerge, effect.callee)
		}
		return
	}
	summary.effectSet[effect.key()] = effect
	summary.effects = append(summary.effects, effect)
	summary.changed = true
	resolver.counts.updates++
	resolver.trace.grow(summary, traceGrowEffect, effect.callee)
	if effect.kind == mapEffectCall || effect.kind == mapEffectExternal || effect.kind == mapEffectRecursion {
		resolver.counts.residuals++
	}
	// A value read through a global names no input, so another summary's leak
	// of the same fact, such as a caller's copy of its callee's, reads the
	// same memory again and adds nothing to the index.
	if effect.kind == mapEffectExternal && !resolver.leaking[effect.callee] {
		for fact := effect.callee; fact != nil; fact = fact.base {
			if mapLeaks(fact) {
				resolver.leaking[effect.callee] = true
				resolver.leaks = append(resolver.leaks, mapGlobalLeak{summary: summary, effect: effect})
				resolver.lateFact(summary.fn)
				break
			}
		}
	}
}

// call evaluates one call of summary's function and records what it does.
func (resolver *mapDependencyInvocations) call(summary *mapSummary, site ssa.CallInstruction, guard *mapGuard) [][]*mapFact {
	common := site.Common()
	var args []*mapFactSet
	if common.IsInvoke() {
		args = append(args, resolver.set(resolver.factsOf(summary, common.Value)))
	}
	for _, argument := range common.Args {
		args = append(args, resolver.set(resolver.factsOf(summary, argument)))
	}
	var results [][]*mapFact
	out := &mapOutcome{}
	ctx := &mapApply{summary: summary, inner: site, prefix: resolver.chain(site, nil), guard: guard, out: out, results: &results}
	resolver.dispatch(ctx, common, args)
	summary.calls[site] = &mapCallRecord{site: site, guard: guard, args: resolver.list(args), outcome: out}
	for _, effect := range out.effects {
		held := *effect
		resolver.addEffect(summary, &held)
	}
	for _, fn := range out.invoked {
		if !slices.Contains(summary.invoked, fn) {
			summary.invoked = append(summary.invoked, fn)
			summary.changed = true
			resolver.trace.grow(summary, traceGrowInvoked, nil)
		}
	}
	return results
}

func (resolver *mapDependencyInvocations) dispatch(ctx *mapApply, common *ssa.CallCommon, args []*mapFactSet) {
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		resolver.builtin(ctx, builtin.Name(), args)
		return
	}
	if common.IsInvoke() {
		for _, receiver := range args[0].facts {
			resolver.invokeMethod(ctx, receiver, resolver.methodKey(common.Method), args)
		}
		return
	}
	if fn, ok := common.Value.(*ssa.Function); ok {
		resolver.applyFunction(ctx, fn, args, false)
		return
	}
	for _, callee := range resolver.factsOf(ctx.summary, common.Value) {
		resolver.invokeFact(ctx, callee, args)
	}
}

func (resolver *mapDependencyInvocations) methodKey(method *types.Func) string {
	key := method.Name()
	if method.Pkg() != nil {
		key = method.Pkg().Path() + "." + key
	}
	resolver.methodObjects[key] = method
	return key
}

func (resolver *mapDependencyInvocations) builtin(ctx *mapApply, name string, args []*mapFactSet) {
	switch name {
	case "append":
		call, ok := ctx.inner.(*ssa.Call)
		if !ok || len(args) == 0 {
			return
		}
		// append may write into its first argument's array or a new one, the
		// call's own cell; both hold every element.
		cell := resolver.intern(mapFactKey{kind: mapFactCell, value: call, fn: ctx.summary.fn})
		arrays := []*mapFact{cell}
		for _, fact := range args[0].facts {
			if fact.kind != mapFactNil {
				mapUnion(&arrays, fact)
			}
		}
		elements := resolver.loadAll(ctx.summary, args[0].facts, "[]")
		if len(args) > 1 {
			mapUnion(&elements, resolver.loadAll(ctx.summary, args[1].facts, "[]")...)
		}
		if !ctx.final {
			resolver.storeThrough(ctx.summary, arrays, "[]", elements, ctx.guard, ctx.inner)
		}
		ctx.result(0, arrays...)
	case "copy":
		if len(args) > 1 && !ctx.final {
			resolver.storeThrough(ctx.summary, args[0].facts, "[]", resolver.loadAll(ctx.summary, args[1].facts, "[]"), ctx.guard, ctx.inner)
		}
		ctx.result(0, resolver.data(nil))
	case "ssa:wrapnilchk":
		if len(args) > 0 {
			ctx.result(0, args[0].facts...)
		}
	case "recover":
		ctx.result(0, resolver.unknown(ctx.inner.Pos(), "recovered value"))
	case "Add", "Slice", "SliceData", "String", "StringData":
		// unsafe's pointer arithmetic names memory no fact names.
		position := ctx.summary.fn.Prog.Fset.Position(ctx.inner.Pos())
		ctx.result(0, resolver.unknown(ctx.inner.Pos(), mapConversionReason+"unsafe."+name+" at "+position.String()))
	default:
		ctx.result(0, resolver.data(nil))
	}
}

func (resolver *mapDependencyInvocations) plainResults(ctx *mapApply, signature *types.Signature, fact *mapFact) {
	for at := range signature.Results().Len() {
		typ := signature.Results().At(at).Type()
		if resolver.typeHoldsCode(typ) {
			ctx.result(at, fact)
		} else {
			ctx.result(at, resolver.data(nil))
		}
	}
}

func (resolver *mapDependencyInvocations) signatureHoldsCode(fn *ssa.Function) bool {
	signature := fn.Signature
	if signature.Recv() != nil && resolver.typeHoldsCode(signature.Recv().Type()) {
		return true
	}
	for _, tuple := range []*types.Tuple{signature.Params(), signature.Results()} {
		for at := range tuple.Len() {
			if resolver.typeHoldsCode(tuple.At(at).Type()) {
				return true
			}
		}
	}
	for _, variable := range fn.FreeVars {
		if resolver.typeHoldsCode(variable.Type()) {
			return true
		}
	}
	return false
}

// mapPackageInitializer is go/ssa's Synthetic name for a package's init.
const mapPackageInitializer = "package initializer"

// applyFunction applies fn at ctx's call with inputs in ctx's terms.
func (resolver *mapDependencyInvocations) applyFunction(ctx *mapApply, fn *ssa.Function, inputs []*mapFactSet, dynamic bool) {
	// Only an importing package initializer calls one: each runs once, in a
	// heap of its own, whose stores, cells and effects no importer copies
	// (initialization).
	if fn.Synthetic == mapPackageInitializer {
		return
	}
	if resolver.writer(fn) {
		ctx.effect(mapEffect{kind: mapEffectWrite, site: ctx.inner})
		resolver.plainResults(ctx, fn.Signature, resolver.data(nil))
		return
	}
	if at := mapRuntimeCallback(fn); at >= 0 {
		origin := fn
		if generic := fn.Origin(); generic != nil {
			origin = generic
		}
		var arguments []*mapFactSet
		if origin.Name() == "AddCleanup" && len(inputs) > 2 {
			arguments = inputs[2:3]
		}
		if at < len(inputs) {
			// The handoff's own results are not what its callback returns.
			handoff := *ctx
			handoff.results = new([][]*mapFact)
			for _, callback := range inputs[at].facts {
				resolver.invokeFact(&handoff, callback, arguments)
			}
		}
		resolver.plainResults(ctx, fn.Signature, resolver.data(nil))
		return
	}
	// A call through reflect can run code no call graph edge shows.
	if mapReflectInvoker(fn) {
		ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "call through reflect (" + fn.String() + ")"})
	}
	if len(fn.Blocks) == 0 {
		resolver.opaque(ctx, fn, inputs)
		return
	}
	// A function whose results cannot hold code needs no summary unless it
	// may store code into memory its callers can read: its results are plain
	// data, but a result that every return gives as a constant keeps it, so
	// a branch on a nil or boolean it returns can rule out a write.
	if !resolver.relevant[fn] && !resolver.mutating[fn] && !resolver.signatureHoldsCode(fn) {
		resolver.constantResults(ctx, fn)
		return
	}
	callee := resolver.summary(fn)
	resolver.apply(ctx, callee, inputs)
	dynamic = dynamic || fn.Parent() != nil || ctx.inner != nil && resolver.dependency(ctx.inner.Parent())
	if !resolver.dependency(fn) && mapFunctionSyntax(fn) != nil {
		target := mapTarget{fn: fn, inputs: resolver.list(inputs), dynamic: dynamic, chain: ctx.prefix, recursive: ctx.recursive}
		if !slices.Contains(ctx.out.targets, target) {
			ctx.out.targets = append(ctx.out.targets, target)
		}
		if dynamic && !slices.Contains(ctx.out.invoked, fn) {
			ctx.out.invoked = append(ctx.out.invoked, fn)
		}
	}
}

// mapReflectInvoker reports whether fn is a reflect entry point that can run
// code: Value.Call and Value.CallSlice (also after Method or MethodByName),
// and MakeFunc, whose result runs the function it is given.
func mapReflectInvoker(fn *ssa.Function) bool {
	if origin := fn.Origin(); origin != nil {
		fn = origin
	}
	if fn.Pkg == nil || fn.Pkg.Pkg.Path() != "reflect" {
		return false
	}
	if fn.Signature.Recv() == nil {
		return fn.Name() == "MakeFunc"
	}
	return (fn.Name() == "Call" || fn.Name() == "CallSlice") && mapTypeName(mapDereference(fn.Signature.Recv().Type())) == "reflect.Value"
}

// opaque is a call of a body Go cannot read. It may invoke any code it can
// reach from what it takes; what it returns that can hold code is unknown.
func (resolver *mapDependencyInvocations) opaque(ctx *mapApply, fn *ssa.Function, inputs []*mapFactSet) {
	var parameters []types.Type
	if fn.Signature.Recv() != nil {
		parameters = append(parameters, fn.Signature.Recv().Type())
	}
	for at := range fn.Signature.Params().Len() {
		parameters = append(parameters, fn.Signature.Params().At(at).Type())
	}
	for at, input := range inputs {
		if at >= len(parameters) {
			break
		}
		// Every parameter that can hold code is read, through what it
		// points to and holds; plain data cannot reach code.
		if !resolver.mayHoldRelevant(parameters[at]) {
			continue
		}
		for _, fact := range input.facts {
			resolver.external(ctx, fact)
		}
	}
	resolver.plainResults(ctx, fn.Signature, resolver.unknown(fn.Pos(), "result of a body Go cannot read ("+fn.String()+")"))
}

// external records what handing fact to a body Go cannot read may do: it may
// call any function it reaches, through the cells, globals and addresses fact
// names. A value its caller supplies is left for the caller to read.
func (resolver *mapDependencyInvocations) external(ctx *mapApply, fact *mapFact) {
	resolver.externalWalk(ctx, fact, map[*mapFact]bool{})
}

func (resolver *mapDependencyInvocations) externalWalk(ctx *mapApply, fact *mapFact, seen map[*mapFact]bool) {
	// A boxed value's methods are code the body may call.
	if fact.typ != nil && resolver.methodsRelevant(fact.typ) {
		ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "value whose methods reach a graph writer or store code given to a body Go cannot read (" + fact.typ.String() + ")"})
	}
	fact = resolver.untyped(fact)
	if seen[fact] {
		return
	}
	seen[fact] = true
	residual := func() {
		ctx.effect(mapEffect{kind: mapEffectExternal, callee: fact, site: ctx.inner, chain: ctx.prefix, recursive: ctx.recursive})
	}
	switch {
	case fact.kind == mapFactFunc || fact.kind == mapFactClosure:
		switch {
		case fact.fn != nil && resolver.relevant[fact.fn]:
			ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "graph-relevant function given to a body Go cannot read"})
		case fact.fn != nil && resolver.mutating[fact.fn]:
			// It reaches no writer, but its stores can change what a later
			// read finds, and the body may run it.
			ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "function that may store code given to a body Go cannot read"})
		}
		for list := fact.args; list != nil; list = list.next {
			for _, inner := range list.set.facts {
				resolver.externalWalk(ctx, inner, seen)
			}
		}
	case fact.kind == mapFactUnknown:
		ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "unknown value given to a body Go cannot read: " + fact.path})
	case fact.kind == mapFactBounded || fact.kind == mapFactUnsafe || fact.kind == mapFactTainted:
		// What the location can hold, for the body to run.
		resolver.externalLocation(ctx, fact, seen, residual)
	case mapSymbolic(fact):
		residual()
	case fact.kind == mapFactAddress:
		resolver.externalWalk(ctx, fact.base, seen)
	case fact.kind == mapFactCell:
		owner := resolver.summaries[fact.fn]
		if fact.fn == ctx.summary.fn {
			owner = ctx.summary
		}
		if owner == nil {
			ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "cell with no summary given to a body Go cannot read"})
			return
		}
		for _, stored := range owner.byBase[fact] {
			resolver.externalWalk(ctx, stored.value, seen)
		}
		if resolver.resolving && owner.escaped[fact]&mapEscapeGlobal != 0 {
			for _, held := range resolver.storesThroughGlobals(fact) {
				for _, value := range resolver.lift(held.summary, held.store.value, map[*mapFact]bool{}) {
					resolver.externalWalk(ctx, value, seen)
				}
			}
		}
		// A cell that leaves its function can be filled by the callers, which
		// read it again with their stores.
		if owner == ctx.summary && owner.escaped[fact]&mapEscapeOther != 0 && !ctx.final {
			residual()
		}
	case fact.kind == mapFactGlobal:
		if !resolver.resolving {
			residual()
			return
		}
		for _, fn := range resolver.globalUses[fact.value.(*ssa.Global)] {
			user := resolver.summary(fn)
			for _, stored := range user.byBase[fact] {
				for _, value := range resolver.lift(user, stored.value, map[*mapFact]bool{}) {
					resolver.externalWalk(ctx, value, seen)
				}
			}
		}
	}
}

// invokeFact calls the value fact names.
func (resolver *mapDependencyInvocations) invokeFact(ctx *mapApply, fact *mapFact, args []*mapFactSet) {
	fact = resolver.untyped(fact)
	switch {
	case fact.kind == mapFactFunc:
		resolver.applyFunction(ctx, fact.fn, args, true)
	case fact.kind == mapFactClosure:
		if fact.fn == nil {
			resolver.unresolvedCall(ctx, fact, nil)
			return
		}
		resolver.applyFunction(ctx, fact.fn, append(slices.Clone(args), fact.args.sets()...), true)
	case fact.kind == mapFactNil:
	case mapSymbolic(fact):
		resolver.residualCall(ctx, fact, "", args)
	default:
		resolver.unresolvedCall(ctx, fact, nil)
	}
}

// invokeMethod calls method on receiver; args[0] is the receiver's set.
func (resolver *mapDependencyInvocations) invokeMethod(ctx *mapApply, receiver *mapFact, method string, args []*mapFactSet) {
	called := append([]*mapFactSet{resolver.set([]*mapFact{resolver.untyped(receiver)})}, args[1:]...)
	switch {
	case receiver.kind == mapFactNil && receiver.typ == nil:
	case mapConverted(receiver):
		// Its dynamic type may be any: the bits came through unsafe.Pointer.
		resolver.unresolvedCall(ctx, receiver, resolver.methodObjects[method])
	case receiver.typ != nil:
		fn := resolver.methodOf(receiver.typ, resolver.methodObjects[method])
		if fn == nil {
			resolver.unresolvedCall(ctx, receiver, resolver.methodObjects[method])
			return
		}
		resolver.applyFunction(ctx, fn, called, true)
	case mapSymbolic(receiver):
		resolver.residualCall(ctx, receiver, method, append([]*mapFactSet{resolver.set([]*mapFact{receiver})}, args[1:]...))
	default:
		resolver.unresolvedCall(ctx, receiver, resolver.methodObjects[method])
	}
}

// methodOf is the method a value of dynamic type typ runs for method. A type
// whose method go/ssa cannot build, such as one with type parameters left
// open, has none here, and its call stays unresolved.
func (resolver *mapDependencyInvocations) methodOf(typ types.Type, method *types.Func) (found *ssa.Function) {
	if method == nil || resolver.program == nil {
		return nil
	}
	selection := resolver.program.MethodSets.MethodSet(typ).Lookup(method.Pkg(), method.Name())
	if selection == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			found = nil
		}
	}()
	return resolver.program.MethodValue(selection)
}

// residualCall records a call of a value the caller supplies and stands for
// each result by a token the caller resolves. Where the call graph shows the
// call can reach no graph writer or handoff, and can store no code into
// memory a caller reads (mayAffect), the call itself is no effect.
func (resolver *mapDependencyInvocations) residualCall(ctx *mapApply, callee *mapFact, method string, args []*mapFactSet) {
	list := resolver.list(args)
	if ctx.inner == nil || resolver.mayAffect(ctx.inner) || !resolver.pruned(ctx.inner) {
		ctx.effect(mapEffect{kind: mapEffectCall, callee: callee, method: method, args: list, site: ctx.inner, chain: ctx.prefix, recursive: ctx.recursive})
	}
	if ctx.inner == nil {
		return
	}
	results := ctx.inner.Common().Signature().Results()
	// A token whose callee or arguments hold a token of the same call would
	// grow with each pass round a loop, so its results are unknown.
	nested := mapHoldsResult(callee, ctx.inner)
	for list := list; list != nil && !nested; list = list.next {
		for _, fact := range list.set.facts {
			nested = nested || mapHoldsResult(fact, ctx.inner)
		}
	}
	for at := range results.Len() {
		typ := results.At(at).Type()
		switch {
		case !resolver.typeHoldsCode(typ) && !mapBoolean(typ) && !mapNilable(typ):
			ctx.result(at, resolver.data(nil))
		case nested:
			ctx.result(at, resolver.unknown(ctx.inner.Pos(), "result of a call that takes its own result"))
		default:
			token := resolver.intern(mapFactKey{kind: mapFactResult, base: callee, path: method, site: ctx.inner, index: at, args: list})
			// Like an effect, a token one chain names keeps it; one that more
			// than one chain reaches names its cells by none.
			if prior, known := resolver.resultChains[token]; !known {
				resolver.resultChains[token] = ctx.prefix
			} else if prior != ctx.prefix {
				resolver.mergedResults[token] = true
			}
			if ctx.recursive {
				resolver.mergedResults[token] = true
			}
			ctx.result(at, token)
		}
	}
}

func mapHoldsResult(fact *mapFact, site ssa.CallInstruction) bool {
	if fact == nil {
		return false
	}
	if fact.kind == mapFactResult && fact.site == site {
		return true
	}
	if mapHoldsResult(fact.base, site) {
		return true
	}
	for list := fact.args; list != nil; list = list.next {
		for _, inner := range list.set.facts {
			if mapHoldsResult(inner, site) {
				return true
			}
		}
	}
	return false
}

// unresolvedCall is a call of a value no fact names. It is a finding only where
// the call graph shows the call could reach a graph writer, or store code into
// memory a caller reads (mayAffect), or cannot be read for it (see pruned).
func (resolver *mapDependencyInvocations) unresolvedCall(ctx *mapApply, callee *mapFact, method *types.Func) {
	if ctx.inner != nil && (resolver.runtimeSites[ctx.inner] || resolver.mayAffect(ctx.inner) || !resolver.pruned(ctx.inner) ||
		mapConverted(callee) || len(resolver.candidates(ctx.inner)) == 0 && method == nil) {
		detail := "called value"
		if reason := mapUnsafeDetail(callee); reason != "" {
			detail += " (" + reason + ")"
		}
		ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: detail})
		resolver.counts.pruneKept++
	} else if ctx.inner != nil {
		resolver.counts.pruneDropped++
	}
	if ctx.inner != nil {
		// A call of an unsafe-derived value returns one too, which names no
		// location.
		result := resolver.unknown(ctx.inner.Pos(), "result of an unresolved call")
		if mapConverted(callee) {
			position := ctx.inner.Parent().Prog.Fset.Position(ctx.inner.Pos())
			result = resolver.unknown(ctx.inner.Pos(), mapConversionReason+"unsafe memory, by the call at "+position.String())
		}
		resolver.plainResults(ctx, ctx.inner.Common().Signature(), result)
	}
}

// mapConversionReason starts the reason of each unknown value an unsafe
// conversion makes; a value read or selected from it keeps that reason.
const mapConversionReason = "value converted from "

// mapConverted reports whether fact is, or was read from, an unknown value an
// unsafe conversion made, whose calls the call graph may not show.
func mapConverted(fact *mapFact) bool {
	switch fact.kind {
	case mapFactUnsafe, mapFactBounded, mapFactTainted:
		return true
	}
	return fact.kind == mapFactUnknown && strings.HasPrefix(fact.path, mapConversionReason)
}

// mapUnsafeDetail names an unknown fact's reason, or the unsafe conversion an
// unsafe-derived fact came through, for a failure's detail.
func mapUnsafeDetail(fact *mapFact) string {
	switch fact.kind {
	case mapFactUnknown:
		return fact.path
	case mapFactUnsafe, mapFactBounded, mapFactTainted:
		if conversion, ok := fact.value.(*ssa.Convert); ok && conversion.Parent() != nil {
			return "value read through unsafe.Pointer at " + conversion.Parent().Prog.Fset.Position(conversion.Pos()).String()
		}
		return "value read through unsafe.Pointer"
	}
	return ""
}

// mapCallable reports whether a conversion makes a function, a pointer to
// one, or a value that a call runs as it is.
func mapCallable(conversion *ssa.Convert) bool {
	typ := types.Unalias(conversion.Type()).Underlying()
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem()).Underlying()
	}
	if _, function := typ.(*types.Signature); function {
		return true
	}
	if conversion.Referrers() != nil {
		for _, use := range *conversion.Referrers() {
			if site, ok := use.(ssa.CallInstruction); ok && site.Common().Value == ssa.Value(conversion) {
				return true
			}
		}
	}
	return false
}

// pruned reports whether the call-graph prune may drop an unresolved call at
// site: not inside a generic body or an instantiation of one, whose calls of
// a type parameter's method or a function value the call graph may not see.
func (resolver *mapDependencyInvocations) pruned(site ssa.CallInstruction) bool {
	fn := site.Parent()
	return fn.Origin() == nil && (fn.TypeParams() == nil || fn.TypeParams().Len() == 0)
}

// calledFromRepository reports whether a repository function may call fn.
func (resolver *mapDependencyInvocations) calledFromRepository(fn *ssa.Function) bool {
	if node := resolver.graph.Nodes[fn]; node != nil {
		for _, edge := range node.In {
			if !resolver.dependency(edge.Caller.Func) {
				return true
			}
		}
	}
	return false
}

// mapCalleeName names the body a call hands a value to.
func mapCalleeName(site ssa.CallInstruction) string {
	if site == nil {
		return "a body Go cannot read"
	}
	return site.Common().String()
}

// concat is prefix followed by chain, and whether a call would repeat.
func (resolver *mapDependencyInvocations) concat(prefix, chain *mapSiteChain) (*mapSiteChain, bool) {
	if prefix == nil {
		return chain, false
	}
	var sites []ssa.CallInstruction
	for at := prefix; at != nil; at = at.next {
		sites = append(sites, at.site)
	}
	for at := chain; at != nil; at = at.next {
		if slices.Contains(sites, at.site) {
			return chain, true
		}
	}
	joined := chain
	for at := len(sites) - 1; at >= 0; at-- {
		joined = resolver.chain(sites[at], joined)
	}
	return joined, false
}

// mapSubst puts a call's facts for callee's inputs, in ctx's terms.
type mapSubst struct {
	resolver *mapDependencyInvocations
	ctx      *mapApply
	callee   *mapSummary
	inputs   []*mapFactSet
	memo     map[*mapFact][]*mapFact
	// identity reads the callee's own facts again in its own final heap.
	identity bool
	// cyclic is set for an application of a summary that is being built or
	// applied: one a call cycle reached again (see below).
	cyclic bool
}

func (resolver *mapDependencyInvocations) substitution(ctx *mapApply, callee *mapSummary, inputs []*mapFactSet) *mapSubst {
	return &mapSubst{resolver: resolver, ctx: ctx, callee: callee, inputs: inputs, memo: map[*mapFact][]*mapFact{}}
}

// inMode is sub for an application under ctx's recursion mode and, when
// cyclic, the cycle rule: a substitution memoises its facts for one mode, so
// another mode gets a substitution of its own.
func (sub *mapSubst) inMode(ctx *mapApply, cyclic bool) *mapSubst {
	if sub.ctx.recursive == ctx.recursive && sub.cyclic == cyclic {
		return sub
	}
	other := sub.resolver.substitution(ctx, sub.callee, sub.inputs)
	other.identity, other.cyclic = sub.identity, cyclic
	return other
}

// below is the substituted base of fact. In a cyclic application a base that
// comes back deeper than it was, such as the input's own field passed down a
// recursive call, would make the token one level deeper on each pass round
// the cycle, with no end in a recursive structure. That base is unknown, so
// what is read through it fails where it is called, stored as code or handed
// away. A base that comes back no deeper, such as a cell, is read as usual.
func (sub *mapSubst) below(fact *mapFact) []*mapFact {
	bases := sub.of(fact.base)
	if !sub.cyclic {
		return bases
	}
	depth := mapDepth(fact.base)
	var found []*mapFact
	for _, base := range bases {
		if mapDepth(base) > depth {
			base = sub.resolver.unknown(token.NoPos, "value a recursive call reads below what it is passed")
		}
		mapUnion(&found, base)
	}
	return found
}

// mapDepth counts the tokens and addresses fact is built on.
func mapDepth(fact *mapFact) int {
	depth := 0
	for ; fact != nil; fact = fact.base {
		switch fact.kind {
		case mapFactLoad, mapFactSelect, mapFactAddress, mapFactResult, mapFactUnsafe, mapFactBounded, mapFactTainted:
			depth++
		default:
			return depth
		}
	}
	return depth
}

func (sub *mapSubst) sets(list *mapSetList) []*mapFactSet {
	var sets []*mapFactSet
	for ; list != nil; list = list.next {
		var facts []*mapFact
		for _, fact := range list.set.facts {
			mapUnion(&facts, sub.of(fact)...)
		}
		sets = append(sets, sub.resolver.set(facts))
	}
	return sets
}

func (sub *mapSubst) all(facts []*mapFact) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		mapUnion(&found, sub.of(fact)...)
	}
	return found
}

func (sub *mapSubst) of(fact *mapFact) []*mapFact {
	if found, ok := sub.memo[fact]; ok {
		sub.resolver.trace.ofHit()
		return found
	}
	defer sub.resolver.trace.pop(sub.resolver.trace.ofMiss(sub, fact))
	resolver, ctx := sub.resolver, sub.ctx
	var found []*mapFact
	switch fact.kind {
	case mapFactInput:
		switch {
		case fact.fn != sub.callee.fn || sub.identity:
			found = []*mapFact{fact}
		case fact.index < len(sub.inputs):
			found = sub.inputs[fact.index].facts
		default:
			found = []*mapFact{resolver.unknown(sub.callee.fn.Pos(), "input the call does not pass")}
		}
	case mapFactCell:
		if fact.fn != sub.callee.fn || sub.identity {
			found = []*mapFact{fact}
			break
		}
		chain, repeated := resolver.concat(ctx.prefix, fact.sites)
		if repeated || ctx.recursive {
			found = []*mapFact{resolver.unknown(fact.value.Pos(), "cell a recursive call makes")}
			break
		}
		found = []*mapFact{resolver.intern(mapFactKey{kind: mapFactCell, value: fact.value, fn: ctx.summary.fn, sites: chain})}
	case mapFactClosure:
		captures := sub.sets(fact.args)
		closure := resolver.intern(mapFactKey{kind: mapFactClosure, fn: fact.fn, value: fact.value, args: resolver.list(captures)})
		for _, set := range captures {
			for _, inner := range set.facts {
				if maker, ok := fact.value.(*ssa.MakeClosure); ok && mapHoldsClosure(inner, maker) {
					closure = resolver.unknown(fact.value.Pos(), "closure that captures itself")
				}
			}
		}
		found = []*mapFact{closure}
	case mapFactAddress:
		found = resolver.addresses(sub.below(fact), fact.path)
	case mapFactLoad:
		found = resolver.loadAll(ctx.summary, sub.below(fact), fact.path)
	case mapFactSelect:
		found = resolver.selectAll(ctx.summary, sub.below(fact), fact.path)
	case mapFactResult:
		chain, repeated := resolver.concat(ctx.prefix, resolver.resultChains[fact])
		var results [][]*mapFact
		nested := &mapApply{
			summary: ctx.summary, final: true, inner: fact.site, prefix: chain,
			recursive: repeated || ctx.recursive || resolver.mergedResults[fact],
			out:       &mapOutcome{}, results: &results,
		}
		args := sub.sets(fact.args)
		for _, callee := range sub.below(fact) {
			if fact.path != "" {
				resolver.invokeMethod(nested, callee, fact.path, args)
			} else {
				resolver.invokeFact(nested, callee, args)
			}
		}
		if fact.index < len(results) {
			found = results[fact.index]
		}
	case mapFactUnsafe, mapFactBounded, mapFactTainted:
		for _, base := range sub.below(fact) {
			mapUnion(&found, resolver.located(fact.kind, base, fact.path, fact.value)...)
		}
	default:
		found = []*mapFact{fact}
	}
	if fact.typ != nil && fact.kind != mapFactData {
		found = resolver.boxed(found, fact.typ)
	}
	sub.memo[fact] = found
	return found
}

// mapApplication is one application of a summary: its callee, the function
// whose heap the application reads, and its inputs.
type mapApplication struct {
	callee, heap *mapSummary
	inputs       *mapSetList
}

// mapPending is what an application in progress has returned so far; used is
// set once the same application, reached again inside itself, returned it.
type mapPending struct {
	results [][]*mapFact
	used    bool
}

// apply applies callee's summary at ctx's call. An application a call cycle
// reaches again inside itself is not entered again. With the same inputs in
// the same heap it is the same computation: it returns what the outer one has
// returned so far, and the outer one runs again until that stops growing, so
// the result is the cycle's fixed point; what it does, the outer one does.
// Any other application of a summary that is being built or applied is
// cyclic: its cells are unknown, and so is what it reads below its inputs
// (mapSubst.below), so the facts a cycle makes are finitely many.
func (resolver *mapDependencyInvocations) apply(ctx *mapApply, callee *mapSummary, inputs []*mapFactSet) {
	key := mapApplication{callee: callee, heap: ctx.summary, inputs: resolver.list(inputs)}
	if pending := resolver.applying[key]; pending != nil {
		resolver.trace.applyHit(callee, key)
		pending.used = true
		for at, facts := range pending.results {
			ctx.result(at, facts...)
		}
		return
	}
	cyclic := callee.state == 1 || resolver.applied[callee] > 0
	defer resolver.trace.applyEnd(resolver.trace.applyBegin(ctx, callee, key, cyclic))
	pending := &mapPending{}
	resolver.applying[key] = pending
	resolver.applied[callee]++
	defer func() {
		delete(resolver.applying, key)
		resolver.applied[callee]--
	}()
	applied := *ctx
	applied.recursive = ctx.recursive || cyclic
	for {
		var results [][]*mapFact
		applied.results = &results
		resolver.applyOnce(&applied, callee, inputs, cyclic)
		if !pending.used || mapCovers(pending.results, results) {
			for at, facts := range results {
				ctx.result(at, facts...)
			}
			return
		}
		resolver.trace.applyAgain(callee, pending.results, results)
		pending.results, pending.used = results, false
	}
}

// mapCovers reports whether every fact of found is in known, result by result.
func mapCovers(known, found [][]*mapFact) bool {
	for at, facts := range found {
		for _, fact := range facts {
			if at >= len(known) || !slices.Contains(known[at], fact) {
				return false
			}
		}
	}
	return true
}

// applyOnce applies callee's summary at ctx's call once.
func (resolver *mapDependencyInvocations) applyOnce(ctx *mapApply, callee *mapSummary, inputs []*mapFactSet, cyclic bool) {
	defer resolver.trace.applyOnceEnd(ctx, resolver.trace.applyOnceBegin(ctx, callee, inputs), inputs)
	sub := resolver.substitution(ctx, callee, inputs)
	sub.cyclic = cyclic
	for at, facts := range callee.returns {
		found := sub.all(facts)
		if callee.state == 1 {
			mapUnion(&found, resolver.unknown(callee.fn.Pos(), "value a recursive call returns"))
		}
		ctx.result(at, found...)
	}
	if !ctx.final {
		for _, stored := range callee.stores {
			live, guard := resolver.holds(stored.guard, sub.of)
			resolver.trace.scanned(traceScanStore, live)
			if !live {
				continue
			}
			resolver.trace.storeCopied(callee, ctx.summary, stored)
			// A store whose base already reads through a global is indexed by
			// the callee's own summary; this copy adds nothing to it.
			bases, values := sub.of(stored.base), sub.of(stored.value)
			resolver.copying = mapThroughGlobal(stored.base)
			combined := resolver.both(ctx.guard, guard)
			copied := resolver.trace.copyBegin(ctx.summary, bases, stored.path, values, combined, ctx.inner)
			resolver.copyStores(ctx.summary, bases, stored.path, values, combined, ctx.inner)
			resolver.trace.copyEnd(copied)
			resolver.copying = false
		}
	}
	if callee.state == 1 && !mapGrounded(inputs) {
		// A recursive call that reads below what its caller was passed. Under
		// the cycle rule its effects would read unknown values where a caller
		// passes a finite structure, so the call is kept whole until a caller
		// grounds its inputs.
		resolver.trace.recursionDeferred()
		ctx.effect(mapEffect{
			kind: mapEffectRecursion, callee: resolver.intern(mapFactKey{kind: mapFactFunc, fn: callee.fn}),
			args: resolver.list(inputs), site: ctx.inner, chain: ctx.prefix, recursive: true,
		})
	} else {
		resolver.applyEffects(ctx, sub, callee.effects)
	}
	for _, fn := range callee.invoked {
		if !slices.Contains(ctx.out.invoked, fn) {
			ctx.out.invoked = append(ctx.out.invoked, fn)
		}
	}
}

// mapGrounded reports whether no fact of sets is built on a read: an
// application over them reads only memory they name, so recursion through
// them ends with the structure they name.
func mapGrounded(sets []*mapFactSet) bool {
	for _, set := range sets {
		for _, fact := range set.facts {
			for inner := fact; inner != nil; inner = inner.base {
				switch inner.kind {
				case mapFactLoad, mapFactSelect, mapFactResult, mapFactTainted:
					return false
				}
			}
		}
	}
	return true
}

// mapThroughGlobal reports whether a store's base reads through a global and
// names no input: storesThroughGlobals reads such a store's base again.
func mapThroughGlobal(base *mapFact) bool {
	return base.kind != mapFactGlobal && mapNamesGlobal(base) && !mapNamesInput(base)
}

// applyEffects lifts effects of sub's callee into ctx, resolving each call of
// a value that the call's inputs now name.
func (resolver *mapDependencyInvocations) applyEffects(ctx *mapApply, sub *mapSubst, effects []*mapEffect) {
	for _, effect := range effects {
		live, guard := resolver.holds(effect.guard, sub.of)
		resolver.trace.scanned(traceScanEffect, live)
		if !live {
			continue
		}
		chain, repeated := resolver.concat(ctx.prefix, effect.chain)
		resolver.trace.concat(repeated)
		nested := &mapApply{
			summary: ctx.summary, final: ctx.final, inner: effect.site, prefix: chain,
			recursive: repeated || effect.recursive || ctx.recursive, guard: resolver.both(ctx.guard, guard),
			out: ctx.out, results: new([][]*mapFact),
		}
		switch effect.kind {
		case mapEffectWrite:
			nested.effect(mapEffect{kind: mapEffectWrite, site: effect.site})
		case mapEffectUnknown:
			nested.effect(mapEffect{kind: mapEffectUnknown, site: effect.site, at: effect.at, detail: effect.detail})
		case mapEffectExternal:
			for _, fact := range sub.of(effect.callee) {
				resolver.external(nested, fact)
			}
		case mapEffectTaint:
			var out *mapOutcome
			if !nested.final {
				out = nested.out
			}
			source, _ := effect.at.(*ssa.Convert)
			for _, fact := range sub.of(effect.callee) {
				resolver.taint(nil, out, fact, effect.path, source)
			}
		case mapEffectCall:
			args := sub.sets(effect.args)
			for _, callee := range sub.of(effect.callee) {
				if effect.method != "" {
					resolver.invokeMethod(nested, callee, effect.method, args)
				} else {
					resolver.invokeFact(nested, callee, args)
				}
			}
		case mapEffectRecursion:
			// Grounded inputs name a finite structure, so its recursion is
			// applied; any other inputs keep it for a caller to ground.
			args := sub.sets(effect.args)
			if mapGrounded(args) {
				resolver.applyFunction(nested, effect.callee.fn, args, false)
			} else {
				nested.effect(mapEffect{kind: mapEffectRecursion, callee: effect.callee, args: resolver.list(args), site: effect.site, chain: chain, recursive: true})
			}
		}
	}
}

// root resolves a repository call in its own function, whose inputs stay
// unbound: a call of one of them is a projection the source layer applies in
// its own binding. An unknown fact the call meets is a failure naming the
// root call and the inner call.
func (resolver *mapDependencyInvocations) root(site ssa.CallInstruction) *mapRootResult {
	if prior := resolver.roots[site]; prior != nil {
		return prior
	}
	result := &mapRootResult{closed: true}
	resolver.roots[site] = result
	resolver.counts.roots++
	defer resolver.trace.pop(resolver.trace.root(site))
	summary := resolver.summary(site.Parent())
	record := summary.calls[site]
	if record == nil {
		return result // The function cannot reach the call.
	}
	resolver.publishGlobals()
	resolver.resolving = true
	defer func() { resolver.resolving = false }()
	out := &mapOutcome{}
	for _, effect := range record.outcome.effects {
		out.add(*effect)
	}
	out.targets = slices.Clone(record.outcome.targets)
	out.invoked = slices.Clone(record.outcome.invoked)
	writes, residual := resolver.settle(summary, out, site, result)
	result.writes = writes
	result.closed = !residual
	result.targets, result.invoked = out.targets, out.invoked
	return result
}

// initialization settles a package initializer's own execution in its own
// heap. No importer applies it and no repository call site holds its call,
// so its writes, the calls and handoffs it makes, and the unknown facts it
// meets are settled here, each failure naming the initializer. What a global
// holds is read whole: no order of initialization is assumed, and a callback
// another package registers is among what the initializer can call.
func (resolver *mapDependencyInvocations) initialization(fn *ssa.Function) *mapRootResult {
	resolver.publishGlobals()
	summary := resolver.summary(fn)
	resolver.resolving, resolver.initializing = true, fn
	defer func() { resolver.resolving, resolver.initializing = false, nil }()
	out := &mapOutcome{}
	for _, effect := range summary.effects {
		out.add(*effect)
	}
	result := &mapRootResult{}
	writes, residual := resolver.settle(summary, out, nil, result)
	result.writes, result.closed = writes, !residual
	result.targets, result.invoked = out.targets, out.invoked
	return result
}

// settle resolves out's effects in summary's final heap. A call of a value its
// function's inputs name stays residual; with root set, each such input leaf
// becomes one of root's projections, and each unknown fact a failure.
func (resolver *mapDependencyInvocations) settle(summary *mapSummary, out *mapOutcome, root ssa.CallInstruction, result *mapRootResult) (bool, bool) {
	identity := resolver.identity(summary)
	writes, residual := false, false
	for at := 0; at < len(out.effects); at++ {
		resolver.trace.settled()
		effect := out.effects[at]
		nested := &mapApply{
			summary: summary, final: true, inner: effect.site, prefix: effect.chain,
			recursive: effect.recursive, guard: effect.guard, out: out, results: new([][]*mapFact),
		}
		switch effect.kind {
		case mapEffectWrite:
			writes = true
		case mapEffectUnknown:
			residual = true
			if result != nil {
				resolver.fail(root, effect.where(), effect.detail)
			}
		case mapEffectExternal:
			for _, fact := range identity.of(effect.callee) {
				// Memory of an input handed through an unsafe-derived
				// pointer is the input's, for its callers to read.
				if mapConverted(fact) && fact.base != nil && mapSymbolic(resolver.untyped(fact.base)) {
					fact = resolver.untyped(fact.base)
				}
				if mapSymbolic(fact) {
					residual = true
					if result != nil {
						resolver.lifted(summary, fact, effect, root, result, out)
					}
					continue
				}
				resolver.external(nested, fact)
			}
		case mapEffectCall:
			args := identity.sets(effect.args)
			for _, callee := range identity.of(effect.callee) {
				if mapSymbolic(callee) {
					residual = true
					if result != nil {
						resolver.lifted(summary, callee, effect, root, result, out)
					}
					continue
				}
				if effect.method != "" {
					resolver.invokeMethod(nested, callee, effect.method, args)
				} else {
					resolver.invokeFact(nested, callee, args)
				}
			}
		case mapEffectRecursion:
			args := identity.sets(effect.args)
			if mapGrounded(args) {
				resolver.applyFunction(nested, effect.callee.fn, args, false)
				break
			}
			// Its inputs read below this function's own, which only a caller
			// binds: the source layer binds a root's call, and refuses a
			// recursive binding, and an initializer has no caller at all.
			residual = true
			switch {
			case resolver.initializing != nil:
				resolver.fail(root, effect.site, "recursive call over values its initializer cannot ground")
			case result != nil:
				result.bind = true
			}
		}
	}
	return writes, residual
}

// lifted handles, at a root, a residual callee that names an input of fn: a
// parameter's leaf is a projection; a free variable takes what each closure of
// fn captures in the enclosing function, and is resolved there.
func (resolver *mapDependencyInvocations) lifted(summary *mapSummary, callee *mapFact, effect *mapEffect, root ssa.CallInstruction, result *mapRootResult, out *mapOutcome) {
	fn := summary.fn
	input := callee
	for input.kind == mapFactLoad || input.kind == mapFactSelect {
		input = input.base
	}
	if input.kind != mapFactInput || input.fn != fn {
		resolver.fail(root, effect.site, "value its function does not keep, given to "+mapCalleeName(effect.site))
		return
	}
	if input.index < len(fn.Params) {
		if effect.kind != mapEffectCall {
			// A caller in the repository reads what it passes; with none,
			// nothing would, so the parameter fails here.
			if !resolver.calledFromRepository(fn) && resolver.mayHoldRelevant(fn.Params[input.index].Type()) {
				resolver.fail(root, effect.site, "parameter "+fn.Params[input.index].Name()+" given to a body Go cannot read ("+mapCalleeName(effect.site)+")")
			}
			return
		}
		projection, ok := resolver.projection(fn, callee, effect)
		if !ok {
			resolver.fail(root, effect.site, "call of an input leaf no projection names")
			return
		}
		for _, prior := range result.projections {
			if prior.position == projection.position && prior.method == projection.method && prior.bindArguments == projection.bindArguments &&
				prior.elements == projection.elements && slices.Equal(prior.fields, projection.fields) {
				return
			}
		}
		result.projections = append(result.projections, projection)
		return
	}
	parent := fn.Parent()
	if parent == nil {
		resolver.fail(root, effect.site, "free variable with no enclosing function")
		return
	}
	enclosing := resolver.summary(parent)
	inputs := make([]*mapFactSet, len(fn.Params)+len(fn.FreeVars))
	for at, parameter := range fn.Params {
		inputs[at] = resolver.set([]*mapFact{resolver.input(fn, at, parameter.Type())})
	}
	for maker, closures := range enclosing.closures {
		if maker.Fn != fn {
			continue
		}
		for _, closure := range closures {
			for at, set := range closure.args.sets() {
				slot := len(fn.Params) + at
				if slot >= len(inputs) {
					continue
				}
				var facts []*mapFact
				if inputs[slot] != nil {
					facts = slices.Clone(inputs[slot].facts)
				}
				mapUnion(&facts, set.facts...)
				inputs[slot] = resolver.set(facts)
			}
		}
	}
	for at := range inputs {
		if inputs[at] == nil {
			inputs[at] = resolver.set([]*mapFact{resolver.unknown(fn.Pos(), "free variable no closure captures")})
		}
	}
	outer := &mapOutcome{}
	ctx := &mapApply{summary: enclosing, final: true, out: outer, results: new([][]*mapFact)}
	sub := resolver.substitution(ctx, summary, inputs)
	lifted := *effect
	lifted.guard = nil
	resolver.applyEffects(ctx, sub, []*mapEffect{&lifted})
	// What the enclosing function resolves is in its terms: its targets keep
	// that function as their heap, so their proofs read its facts.
	writes, _ := resolver.settle(enclosing, outer, root, result)
	if writes {
		out.add(mapEffect{kind: mapEffectWrite, site: effect.site})
	}
	for _, target := range outer.targets {
		if target.heap == nil {
			target.heap = enclosing.fn
		}
		if !slices.Contains(out.targets, target) {
			out.targets = append(out.targets, target)
		}
	}
	for _, invoked := range outer.invoked {
		if !slices.Contains(out.invoked, invoked) {
			out.invoked = append(out.invoked, invoked)
		}
	}
}

// projection names a call of callee, a leaf of one of fn's parameters, as the
// source layer reads it: the parameter, the fields selected from it, and
// whether the call reaches the leaf through a slice's elements.
func (resolver *mapDependencyInvocations) projection(fn *ssa.Function, callee *mapFact, effect *mapEffect) (mapInvocationProjection, bool) {
	var segments []string
	fact := callee
	for fact.kind == mapFactLoad || fact.kind == mapFactSelect {
		segments = append(mapSegments(fact.path), segments...)
		fact = fact.base
	}
	projection := mapInvocationProjection{position: fn.Params[fact.index].Pos()}
	for at, segment := range segments {
		switch {
		case segment == "[]" && at == len(segments)-1:
			projection.elements = true
		case strings.HasPrefix(segment, "[") || strings.HasPrefix(segment, "#"):
			return mapInvocationProjection{}, false
		default:
			projection.fields = append(projection.fields, segment)
		}
	}
	if effect.method != "" {
		projection.method = effect.method[strings.LastIndex(effect.method, ".")+1:]
	}
	projection.bindArguments = effect.method != "" || effect.args != nil
	return projection, true
}

func (resolver *mapDependencyInvocations) identity(summary *mapSummary) *mapSubst {
	ctx := &mapApply{summary: summary, final: true, out: &mapOutcome{}, results: new([][]*mapFact)}
	sub := resolver.substitution(ctx, summary, nil)
	sub.identity = true
	return sub
}

func (resolver *mapDependencyInvocations) fail(root, inner ssa.Instruction, detail string) {
	if resolver.initializing != nil {
		// The initializer's entry stands for the call no source holds.
		root = resolver.initializing.Blocks[0].Instrs[0]
	}
	if inner == nil {
		inner = root
	}
	key := mapInvocationFailure{root, inner}
	if resolver.reported[key] {
		return
	}
	resolver.reported[key] = true
	resolver.counts.unknowns++
	if resolver.initializing != nil {
		resolver.failures = append(resolver.failures, fmt.Errorf("initialization of %s: unresolved graph-relevant %s (inner %s in %s)",
			resolver.initializing, detail, inner.Parent().Prog.Fset.Position(inner.Pos()), strings.TrimSpace(inner.Parent().String())))
		return
	}
	resolver.failures = append(resolver.failures, fmt.Errorf("%s: unresolved graph-relevant %s in %s (inner %s in %s)",
		root.Parent().Prog.Fset.Position(root.Pos()), detail, root.Parent(),
		inner.Parent().Prog.Fset.Position(inner.Pos()), strings.TrimSpace(inner.Parent().String())))
}

// projectCall is root's proof for the source layer: whether the call writes,
// whether that is certain, and each repository function it applies, with what
// each of that function's calls does under the facts of this application.
func (resolver *mapDependencyInvocations) projectCall(root ssa.CallInstruction, lparens map[token.Pos]*ast.CallExpr, typed *mapTypedCalls) *mapTypedCall {
	defer resolver.trace.pop(resolver.trace.project(root))
	result := resolver.root(root)
	proof := &mapTypedCall{closed: result.closed, writes: result.writes}
	resolver.resolving = true
	defer func() { resolver.resolving = false }()
	for _, target := range result.targets {
		heap := root.Parent()
		if target.heap != nil {
			heap = target.heap
		}
		if invocation := resolver.invocation(target, heap, lparens, typed); invocation != nil && !slices.Contains(proof.invocations, invocation) {
			proof.invocations = append(proof.invocations, invocation)
		}
	}
	return proof
}

// initializationProof is the proof of target, a repository function the
// initializer fn applies with the inputs it passes, in fn's own heap, as
// projectCall's are for a root. A proof that is not closed stays so, and the
// unknown fact that left it open is a failure initialization reported.
func (resolver *mapDependencyInvocations) initializationProof(fn *ssa.Function, target mapTarget, lparens map[token.Pos]*ast.CallExpr, typed *mapTypedCalls) *mapTypedInvocation {
	resolver.resolving = true
	defer func() { resolver.resolving = false }()
	heap := fn
	if target.heap != nil {
		heap = target.heap
	}
	return resolver.invocation(target, heap, lparens, typed)
}

// invocation is target's function applied with target's inputs, in heap's
// terms. Equal applications share one proof, which a recursion that reaches
// the same application again gets as it stands.
func (resolver *mapDependencyInvocations) invocation(target mapTarget, heap *ssa.Function, lparens map[token.Pos]*ast.CallExpr, typed *mapTypedCalls) *mapTypedInvocation {
	node := mapFunctionSyntax(target.fn)
	callee := resolver.summaries[target.fn]
	if node == nil || resolver.dependency(target.fn) || callee == nil {
		return nil
	}
	// A function with no effect does the same under every application: one
	// closed proof with no write stands for all of them.
	if len(callee.effects) == 0 {
		if prior := resolver.quiet[target.fn]; prior != nil {
			resolver.trace.invocationQuiet()
			return prior
		}
		proof := &mapTypedInvocation{function: node, closed: true}
		resolver.quiet[target.fn] = proof
		return proof
	}
	key := mapInvocationKey{fn: target.fn, heap: heap, inputs: target.inputs, recursive: target.recursive}
	// A proof that enters one still being built of the same function in the
	// same heap, with other inputs, is a recursion. It is built under the
	// cycle rule, as the summary's own application is, so its effects, its
	// guards and its children's inputs read nothing below what it is passed,
	// and the proofs below it stay finitely many. Its key keeps its exact
	// inputs, and the rule.
	pair := mapInvocationPair{target.fn, heap}
	key.recursive = key.recursive || resolver.expanding[pair] > 0
	if prior := resolver.invocations[key]; prior != nil {
		resolver.trace.invocationHit(key)
		return prior
	}
	resolver.expanding[pair]++
	defer func() { resolver.expanding[pair]-- }()
	defer resolver.trace.invocationEnd(resolver.trace.invocationBegin(key, target.chain))
	resolver.counts.invocations++
	cyclic := key.recursive
	summary := resolver.summaries[heap]
	inputs := target.inputs.sets()
	apply := func(effects []*mapEffect) (*mapOutcome, bool, bool) {
		out := &mapOutcome{}
		ctx := &mapApply{summary: summary, final: true, prefix: target.chain, recursive: cyclic, out: out, results: new([][]*mapFact)}
		sub := resolver.substitution(ctx, callee, inputs)
		sub.cyclic = cyclic
		resolver.applyEffects(ctx, sub, effects)
		writes, residual := resolver.settle(summary, out, nil, nil)
		return out, writes, residual
	}
	_, writes, residual := apply(callee.effects)
	proof := &mapTypedInvocation{function: node, closed: !residual, writes: writes}
	if writes {
		typed.graph[node] = true
	}
	resolver.invocations[key] = proof
	ctx := &mapApply{summary: summary, final: true, prefix: target.chain, recursive: cyclic, out: &mapOutcome{}, results: new([][]*mapFact)}
	sub := resolver.substitution(ctx, callee, inputs)
	sub.cyclic = cyclic
	// recursion is sub under the cycle rule, for the children it applies to.
	recursion := sub
	if !cyclic {
		mode := *ctx
		mode.recursive = true
		recursion = sub.inMode(&mode, true)
	}
	for site, record := range callee.calls {
		call := lparens[site.Common().Pos()]
		if call == nil {
			continue
		}
		live, _ := resolver.holds(record.guard, sub.of)
		if !live {
			if proof.calls == nil {
				proof.calls = map[*ast.CallExpr]*mapTypedCall{}
			}
			proof.calls[call] = &mapTypedCall{closed: true, skipped: true}
			continue
		}
		out, writes, residual := apply(record.outcome.effects)
		child := &mapTypedCall{closed: !residual, writes: writes}
		var targets []mapTarget
		for _, inner := range record.outcome.targets {
			chain, repeated := resolver.concat(target.chain, inner.chain)
			resolver.trace.invocationChild(inner.fn, repeated)
			// A child whose call repeats one on its chain, or that enters a
			// proof still being built, is a recursion too.
			recursive := cyclic || repeated || inner.recursive || resolver.expanding[mapInvocationPair{inner.fn, heap}] > 0
			under := sub
			if recursive {
				under = recursion
			}
			targets = append(targets, mapTarget{
				fn: inner.fn, inputs: resolver.list(under.sets(inner.inputs)), dynamic: inner.dynamic, chain: chain, recursive: recursive,
			})
		}
		targets = append(targets, out.targets...)
		for _, inner := range targets {
			if invocation := resolver.invocation(inner, heap, lparens, typed); invocation != nil && !slices.Contains(child.invocations, invocation) {
				child.invocations = append(child.invocations, invocation)
			}
		}
		if proof.calls == nil {
			proof.calls = map[*ast.CallExpr]*mapTypedCall{}
		}
		proof.calls[call] = child
	}
	return proof
}

// fits reports whether a pointer of type target, made back from the
// unsafe.Pointer that conversion source took of p, can name only memory
// inside *p: what target points to is no larger than *p, so its field
// selections and constant indexes stay inside it.
func (resolver *mapDependencyInvocations) fits(target types.Type, source ssa.Value) (fits bool) {
	conversion, ok := source.(*ssa.Convert)
	if !ok || resolver.sizes == nil {
		return false
	}
	inner, ok := types.Unalias(target).Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	outer, ok := types.Unalias(conversion.X.Type()).Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	// A type go/types cannot measure, such as one with type parameters
	// left open, names memory of unknown size.
	defer func() {
		if recover() != nil {
			fits = false
		}
	}()
	return resolver.sizes.Sizeof(inner.Elem()) <= resolver.sizes.Sizeof(outer.Elem())
}

// mapTaint is a path inside a location whose unsafe.Pointer source took.
type mapTaint struct {
	path   string
	source ssa.Value
}

type mapLoadKey struct {
	summary *mapSummary
	base    *mapFact
	path    string
}

func mapUnsafePointer(typ types.Type) bool {
	basic, ok := types.Unalias(typ).Underlying().(*types.Basic)
	return ok && basic.Kind() == types.UnsafePointer
}

// taint records that source took unsafe.Pointer of path inside the location
// fact names, and reports whether that is new. A cell or a caller-supplied
// location also becomes a taint effect, which callers apply to their own
// facts for it, to summary's effects or, when summary is nil, to out.
func (resolver *mapDependencyInvocations) taint(summary *mapSummary, out *mapOutcome, fact *mapFact, path string, source *ssa.Convert) bool {
	if source == nil {
		return false
	}
	fact = resolver.untyped(fact)
	switch fact.kind {
	case mapFactAddress, mapFactUnsafe, mapFactBounded:
		joined, ok := mapJoinOnce(fact.path, path)
		if !ok {
			return false // A path that repeats a field names unknown memory already.
		}
		return resolver.taint(summary, out, fact.base, joined, source)
	case mapFactCell, mapFactGlobal:
		added := resolver.recordTaint(fact, path, source)
		if fact.kind == mapFactCell {
			resolver.taintEffect(summary, out, fact, path, source)
		}
		return added
	}
	if mapSymbolic(fact) {
		resolver.taintEffect(summary, out, fact, path, source)
	}
	return false
}

func (resolver *mapDependencyInvocations) taintEffect(summary *mapSummary, out *mapOutcome, fact *mapFact, path string, source *ssa.Convert) {
	effect := mapEffect{kind: mapEffectTaint, callee: fact, path: path, at: source}
	switch {
	case summary != nil:
		resolver.addEffect(summary, &effect)
	case out != nil:
		out.add(effect)
	}
}

// recordTaint adds a taint for the whole run, and reports whether it is new.
// A summary that read the location before read it wrong: one still being
// built passes again; a finished one makes the sweep run again (restart). So
// does a proof that a global's readers are irrelevant which read the
// location, once published; one still being made is made again.
func (resolver *mapDependencyInvocations) recordTaint(base *mapFact, path string, source *ssa.Convert) bool {
	for _, prior := range resolver.taints[base] {
		if prior.path == path && prior.source == ssa.Value(source) {
			return false
		}
	}
	resolver.taints[base] = append(resolver.taints[base], mapTaint{path: path, source: source})
	resolver.trace.taint(base, path, resolver.readers[base])
	if resolver.readersSkipped[base] {
		if resolver.globalUsersReady {
			resolver.stale = true
		} else {
			resolver.readersInvalid = true
		}
	}
	for reader := range resolver.readers[base] {
		if reader.state == 2 {
			resolver.stale = true
		} else {
			reader.changed = true
			resolver.trace.grow(reader, traceGrowTaintReader, nil)
		}
	}
	return true
}

// noteReader records that summary read base, for recordTaint.
func (resolver *mapDependencyInvocations) noteReader(base *mapFact, summary *mapSummary) {
	if base.kind != mapFactCell && (base.kind != mapFactGlobal || !resolver.resolving) {
		return
	}
	readers := resolver.readers[base]
	if readers == nil {
		readers = map[*mapSummary]bool{}
		resolver.readers[base] = readers
	}
	readers[summary] = true
}

// restart forgets every summary, root and proof once a sweep recorded a new
// taint or found a store through a global too late, and reports whether the
// caller must resolve its roots again. Taints and late functions only grow
// and are finitely many, so the sweeps end.
func (resolver *mapDependencyInvocations) restart() bool {
	if !resolver.stale {
		return false
	}
	resolver.stale = false
	resolver.counts.sweeps++
	resolver.trace.restart()
	clear(resolver.summaries)
	resolver.stack, resolver.evaluating = nil, nil
	clear(resolver.globals)
	clear(resolver.foreign)
	resolver.globalStores, resolver.globalStoresRead = nil, 0
	resolver.leaks, resolver.leaksRead = nil, 0
	clear(resolver.leaking)
	resolver.globalUsersReady, resolver.everyGlobalUser, resolver.foreignDirty = false, false, false
	clear(resolver.readersSkipped)
	clear(resolver.leaked)
	clear(resolver.readers)
	clear(resolver.resultChains)
	clear(resolver.mergedResults)
	clear(resolver.roots)
	clear(resolver.reported)
	resolver.failures = nil
	clear(resolver.invocations)
	clear(resolver.expanding)
	clear(resolver.quiet)
	clear(resolver.applying)
	clear(resolver.applied)
	return true
}

// located is a pointer of kind to path inside the location fact names, made
// by the conversion source. A fact that names no location, or a value read
// from unsafe memory, gives an unknown value of unsafe origin.
func (resolver *mapDependencyInvocations) located(kind mapFactKind, fact *mapFact, path string, source ssa.Value) []*mapFact {
	fact = resolver.untyped(fact)
	switch fact.kind {
	case mapFactNil:
		return []*mapFact{fact}
	case mapFactUnknown:
		if mapConverted(fact) {
			return []*mapFact{fact}
		}
		return []*mapFact{resolver.unknown(token.NoPos, mapConversionReason+"unsafe.Pointer of "+fact.path)}
	case mapFactData, mapFactFunc, mapFactClosure, mapFactBool, mapFactTainted:
		return []*mapFact{resolver.unknown(token.NoPos, mapConversionReason+"unsafe.Pointer of memory no fact names")}
	case mapFactAddress, mapFactUnsafe, mapFactBounded:
		joined, ok := mapJoinOnce(fact.path, path)
		if !ok {
			return []*mapFact{resolver.unknown(token.NoPos, mapConversionReason+"unsafe.Pointer of a path that repeats a field")}
		}
		return resolver.located(kind, fact.base, joined, source)
	}
	return []*mapFact{resolver.intern(mapFactKey{kind: kind, base: fact, path: path, value: source})}
}

// unbound replaces each bounded pointer in facts, indexed by a variable at at,
// with an unknown value: it may name memory outside its location.
func (resolver *mapDependencyInvocations) unbound(facts []*mapFact, at ssa.Instruction) []*mapFact {
	var found []*mapFact
	for _, fact := range facts {
		if resolver.untyped(fact).kind != mapFactBounded {
			mapUnion(&found, fact)
			continue
		}
		position := at.Parent().Prog.Fset.Position(at.Pos())
		mapUnion(&found, resolver.unknown(at.Pos(), mapConversionReason+"unsafe.Pointer indexed by a variable at "+position.String()))
	}
	return found
}

// externalLocation walks what the location an unsafe-derived fact names can
// hold, for a handoff to a body Go cannot read: the stores there that overlap
// its path, and, for a location a caller supplies, the caller's.
func (resolver *mapDependencyInvocations) externalLocation(ctx *mapApply, fact *mapFact, seen map[*mapFact]bool, residual func()) {
	base := resolver.untyped(fact.base)
	switch {
	case base.kind == mapFactCell:
		owner := resolver.summaries[base.fn]
		if base.fn == ctx.summary.fn {
			owner = ctx.summary
		}
		if owner == nil {
			ctx.effect(mapEffect{kind: mapEffectUnknown, site: ctx.inner, detail: "cell with no summary given to a body Go cannot read"})
			return
		}
		for _, stored := range owner.byBase[base] {
			if covered, _, partial := mapPathMatch(stored.path, fact.path); covered || partial {
				resolver.externalWalk(ctx, stored.value, seen)
			}
		}
		if owner == ctx.summary && owner.escaped[base]&mapEscapeOther != 0 && !ctx.final {
			residual()
		}
	case mapSymbolic(base):
		residual()
	default:
		resolver.externalWalk(ctx, base, seen)
	}
}

// constantResults gives fn's results at ctx's call, for a function that needs
// no summary: at each result every return gives as a constant, the constants
// returned; elsewhere plain data. A named result a deferred call can change
// is returned by a load, never a constant, so it stays plain data.
func (resolver *mapDependencyInvocations) constantResults(ctx *mapApply, fn *ssa.Function) {
	var returns []*ssa.Return
	for _, block := range fn.Blocks {
		if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
			returns = append(returns, returned)
		}
	}
	for at := range fn.Signature.Results().Len() {
		var found []*mapFact
		for _, returned := range returns {
			literal, ok := returned.Results[at].(*ssa.Const)
			if !ok {
				found = nil
				break
			}
			mapUnion(&found, resolver.constant(literal))
		}
		if len(found) == 0 {
			found = []*mapFact{resolver.data(nil)}
		}
		ctx.result(at, found...)
	}
}

// mayHoldRelevant reports whether a value of typ can hold code that reaches
// a writer: a function of a relevant function's type, an interface that a
// type boxed somewhere into an interface and holding relevant code satisfies,
// an unsafe pointer, or a composite of one of them. By Go's types, no other
// value can hold such code; unsafe conversions are tainted apart.
func (resolver *mapDependencyInvocations) mayHoldRelevant(typ types.Type) bool {
	if known, ok := resolver.relevantTypes.At(typ).(bool); ok {
		return known
	}
	holds := resolver.holdsRelevant(typ, &typeutil.Map{})
	resolver.relevantTypes.Set(typ, holds)
	return holds
}

// holdsRelevant is mayHoldRelevant over the types not already on the way to
// typ: a type met again adds nothing its first visit does not.
func (resolver *mapDependencyInvocations) holdsRelevant(typ types.Type, active *typeutil.Map) bool {
	if active.At(typ) != nil {
		return false
	}
	active.Set(typ, true)
	// A type parameter's underlying type is its constraint, which says
	// nothing of what an instance holds.
	if _, open := types.Unalias(typ).(*types.TypeParam); open {
		return true
	}
	switch typ := types.Unalias(typ).Underlying().(type) {
	case *types.Signature:
		plain := types.NewSignatureType(nil, nil, nil, typ.Params(), typ.Results(), typ.Variadic())
		return resolver.relevantSignatures.At(plain) != nil
	case *types.Interface:
		for _, boxed := range resolver.boxedRelevant {
			if types.Implements(boxed, typ) {
				return true
			}
		}
	case *types.Basic:
		return typ.Kind() == types.UnsafePointer
	case *types.Pointer:
		return resolver.holdsRelevant(typ.Elem(), active)
	case *types.Slice:
		return resolver.holdsRelevant(typ.Elem(), active)
	case *types.Array:
		return resolver.holdsRelevant(typ.Elem(), active)
	case *types.Chan:
		return resolver.holdsRelevant(typ.Elem(), active)
	case *types.Map:
		return resolver.holdsRelevant(typ.Key(), active) || resolver.holdsRelevant(typ.Elem(), active)
	case *types.Struct:
		for at := range typ.NumFields() {
			if resolver.holdsRelevant(typ.Field(at).Type(), active) {
				return true
			}
		}
	case *types.Tuple:
		for at := range typ.Len() {
			if resolver.holdsRelevant(typ.At(at).Type(), active) {
				return true
			}
		}
	}
	return false
}

// methodsRelevant reports whether a method of typ's method set is relevant,
// or may store code into memory its caller can read (mutating).
func (resolver *mapDependencyInvocations) methodsRelevant(typ types.Type) bool {
	affects := func(fn *ssa.Function) bool { return fn != nil && (resolver.relevant[fn] || resolver.mutating[fn]) }
	methods := resolver.program.MethodSets.MethodSet(typ)
	for at := range methods.Len() {
		if affects(resolver.methodValue(methods.At(at))) {
			return true
		}
		if method, ok := methods.At(at).Obj().(*types.Func); ok && affects(resolver.program.FuncValue(method.Origin())) {
			return true
		}
	}
	return false
}

// methodValue is the function a selection runs, or nil where go/ssa cannot
// build it, such as a method of a type with open type parameters.
func (resolver *mapDependencyInvocations) methodValue(selection *types.Selection) (fn *ssa.Function) {
	defer func() {
		if recover() != nil {
			fn = nil
		}
	}()
	return resolver.program.MethodValue(selection)
}
