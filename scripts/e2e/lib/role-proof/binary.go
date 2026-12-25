//go:build ignore

package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type binary struct {
	p         *program
	id        string
	testIDs   []string
	linked    map[*typedPkg]bool
	pkgs      []*typedPkg
	taken     addresses
	sockets   []types.Type
	shared    []*funcNode
	common    []*funcNode
	inCommon  []bool
	roots     int
	state     *state
	read      *reader
	succ      map[*funcNode][]*funcNode
	seedState *state
	heldState *heldTypes

	zero        *zeroLocations
	wide        *state
	statePlaces map[place]bool
	hidden      sync.Mutex
	seedIndex   *sigIndex
	seedHidden  map[*callSite]string
	holdersMu   sync.RWMutex
	holders     map[types.Type]bool
	startsState *startClosure
	eligibleMu  sync.Mutex
	eligible    map[*funcNode]bool
	seedReads   map[*funcNode]baseRead
	layers      []*layer
	testLayer   map[*funcNode]*layer
	layered     atomic.Int64
	alive       atomic.Int64
	mostAlive   atomic.Int64
	reused      atomic.Int64
	reread      atomic.Int64
	diagnostic  *daemonHeapProbe
}

type baseRead struct {
	read  *bodyRead
	base  *state
	track *consulted
}

func (br baseRead) stands(s *state) bool {
	for l := s; l != nil && l != br.base; l = l.parent {
		if br.track.addedIn(l) {
			return false
		}
	}
	return true
}

type layer struct {
	name   string
	helper *funcNode
	built  sync.Once
	state  *state
	reads  map[*funcNode]baseRead
	failed any
	left   atomic.Int64
}

type bubbleSig struct {
	sig  *types.Signature
	desc string
}

func (p *program) newBinary(importPath string, deps []string) *binary {
	b := &binary{
		p:          p,
		id:         importPath + ".test",
		testIDs:    testVariants(importPath),
		linked:     map[*typedPkg]bool{},
		taken:      addresses{vars: map[*types.Var]bool{}, elems: map[types.Type]bool{}},
		holders:    map[types.Type]bool{},
		diagnostic: daemonDiagnostic,
	}
	for _, id := range append(slices.Clone(b.testIDs), deps...) {
		if t := p.l.typed[id]; t != nil && t.types != nil {
			b.linked[t] = true
		}
	}
	for t := range b.linked {
		b.pkgs = append(b.pkgs, t)
		maps.Copy(b.taken.vars, p.taken[t].vars)
		maps.Copy(b.taken.elems, p.taken[t].elems)
	}
	for _, st := range p.sockets {
		if slices.Contains(deps, st.path) {
			b.sockets = append(b.sockets, st.t)
		}
	}
	slices.SortFunc(b.pkgs, func(x, y *typedPkg) int { return strings.Compare(x.id, y.id) })
	var tests []*funcNode
	for _, t := range b.pkgs {
		b.shared = append(b.shared, p.roots[t]...)
		if !slices.Contains(b.testIDs, t.id) {
			continue
		}
		for _, f := range t.files {
			if !strings.HasSuffix(p.fset.PositionFor(f.Package, false).Filename, "_test.go") {
				continue
			}
			for _, declared := range f.Decls {
				fn, ok := declared.(*ast.FuncDecl)
				if !ok || !isRoot(fn) {
					continue
				}
				obj, _ := t.info.Defs[fn.Name].(*types.Func)
				node := p.decls[obj]
				switch {
				case node == nil:
				case setupMain(fn):
					b.shared = append(b.shared, node)
				default:
					tests = append(tests, node)
				}
			}
		}
	}
	b.roots = len(b.shared) + len(tests)
	b.state = newState(b, nil)
	for _, root := range append(slices.Clone(b.shared), tests...) {
		b.state.activate(root)
	}
	b.diagnostic.boundary("before-binary-solve", b)
	b.state.solve()
	b.diagnostic.boundary("after-binary-solve-before-zero", b)
	b.findZero()
	b.diagnostic.boundary("after-zero-before-binary-settle", b)
	b.state.settle()
	b.diagnostic.boundary("after-binary-settle-before-wide", b)
	b.wide = b.candidateState()
	b.succ = map[*funcNode][]*funcNode{}
	for from, tos := range b.state.edges {
		for to := range tos {
			b.succ[from] = append(b.succ[from], to)
		}
		slices.SortFunc(b.succ[from], func(x, y *funcNode) int { return x.id - y.id })
	}
	b.inCommon = make([]bool, p.funcs+1)
	b.common = b.closure(b.shared, b.inCommon, nil)
	b.read = newReader(b.state)
	b.read.binary = true
	b.read.sigs = b.bubbleSigs()
	return b
}

func isRoot(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || fn.Body == nil || fn.Type.Params == nil {
		return false
	}
	params := len(fn.Type.Params.List)
	switch name := fn.Name.Name; {
	case testName(name, "Test"), testName(name, "Benchmark"), testName(name, "Fuzz"):
		return params == 1
	case testName(name, "Example"):
		return params == 0
	}
	return false
}

// setupMain reads a TestMain as cmd/go's isTestFunc does: one whose single parameter is *T, or
// *<name>.T, since the file's name for testing is not known there, is a test; any other runs the
// binary's tests.
func setupMain(fn *ast.FuncDecl) bool {
	if fn.Name.Name != "TestMain" {
		return false
	}
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 || fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return true
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return true
	}
	switch x := star.X.(type) {
	case *ast.Ident:
		return x.Name != "T"
	case *ast.SelectorExpr:
		return x.Sel.Name != "T"
	}
	return true
}

func testName(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(first)
}

func (b *binary) closure(roots []*funcNode, marked, skip []bool) []*funcNode {
	var out []*funcNode
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if marked[fn.id] || (skip != nil && skip[fn.id]) {
			continue
		}
		marked[fn.id] = true
		out = append(out, fn)
		queue = append(queue, b.succ[fn]...)
	}
	return out
}

func (b *binary) walk(test *funcNode, marks []bool) (reached, []*funcNode) {
	own := b.closure([]*funcNode{test}, marks, b.inCommon)
	for _, fn := range own {
		marks[fn.id] = false
	}
	bodies := append(own, b.common...)
	return b.read.reachOf(test, bodies), bodies
}

func (b *binary) testFixpoint(test *funcNode) reached {
	if b.diagnostic != nil {
		b.diagnostic.activeFixpoints.Add(1)
		defer b.diagnostic.activeFixpoints.Add(-1)
	}
	base, memos := b.seed(), []map[*funcNode]baseRead{b.seedReads}
	l := b.testLayer[test]
	if l != nil {
		l.built.Do(func() { b.build(l) })
		if l.failed != nil {
			panic(l.failed)
		}
		base, memos = l.state, []map[*funcNode]baseRead{l.reads, b.seedReads}
		defer b.release(l)
	}
	s := newState(b, base)
	s.candidates = true
	s.activate(test)
	s.settle()
	read := newReader(s)
	read.bin = b
	read.memos = memos
	found := read.reachOf(test, s.reachable())
	b.reused.Add(read.reused.Load())
	b.reread.Add(read.made.Load())
	return found
}

func (b *binary) prepareTestFixpoints() {
	seed := b.seed()
	b.sharedPlaces(nil)
	b.diagnostic.boundary("before-seed-body-read-memo", b)
	b.seedReads = b.readsOn(seed, seed.reachable())
	if b.diagnostic != nil {
		b.diagnostic.captureBinary(b, "after-seed-body-read-memo")
		b.diagnostic.snapshot("after-seed-body-read-memo", 0, b)
	}
}

func (b *binary) readsOn(base *state, bodies []*funcNode) map[*funcNode]baseRead {
	reads := make(map[*funcNode]baseRead, len(bodies))
	for _, fn := range bodies {
		track := newConsulted()
		view := &state{p: base.p, bin: b, parent: base, track: track}
		read := newReader(view).body(fn)
		reads[fn] = baseRead{read: read, base: base, track: track}
	}
	return reads
}

func (b *binary) layer(tests []*funcNode) []int {
	seed := b.seed()
	callers := map[*funcNode]int{}
	calls := make([][]*funcNode, len(tests))
	for i, test := range tests {
		calls[i] = b.calledIn(test, seed)
		for _, h := range calls[i] {
			callers[h]++
		}
	}
	inSeed := make([]bool, b.p.funcs+1)
	for _, fn := range seed.reachable() {
		inSeed[fn.id] = true
	}
	marks := make([]bool, b.p.funcs+1)
	sizes := map[*funcNode]int{}
	size := func(h *funcNode) int {
		if n, ok := sizes[h]; ok {
			return n
		}
		reached := b.closure([]*funcNode{h}, marks, inSeed)
		for _, fn := range reached {
			marks[fn.id] = false
		}
		sizes[h] = len(reached)
		return len(reached)
	}
	picks := make([]*funcNode, len(tests))
	takers := map[*funcNode]int{}
	for i := range tests {
		for _, h := range calls[i] {
			if callers[h] < 2 {
				continue
			}
			if best := picks[i]; best == nil || size(h) > size(best) || size(h) == size(best) && holderName(h) < holderName(best) {
				picks[i] = h
			}
		}
		if picks[i] != nil {
			takers[picks[i]]++
		}
	}
	var helpers []*funcNode
	for h, n := range takers {
		if n > 1 {
			helpers = append(helpers, h)
		}
	}
	slices.SortFunc(helpers, func(x, y *funcNode) int { return strings.Compare(holderName(x), holderName(y)) })
	byHelper := make(map[*funcNode]*layer, len(helpers))
	b.layers, b.testLayer = nil, map[*funcNode]*layer{}
	for _, h := range helpers {
		l := &layer{name: holderName(h), helper: h}
		byHelper[h] = l
		b.layers = append(b.layers, l)
	}
	for i, test := range tests {
		if l := byHelper[picks[i]]; l != nil {
			b.testLayer[test] = l
			l.left.Add(1)
		}
	}
	order := make([]int, len(tests))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(x, y int) int {
		lx, ly := b.testLayer[tests[x]], b.testLayer[tests[y]]
		switch {
		case lx == ly:
			return 0
		case lx == nil:
			return -1
		case ly == nil:
			return 1
		}
		return strings.Compare(lx.name, ly.name)
	})
	return order
}

func (b *binary) layerSummary(tests int) string {
	if len(b.layers) == 0 {
		return ""
	}
	return fmt.Sprintf("%s built holding %s, at most %d alive at once, for %d of its %s", count(len(b.layers), "layer", "layers"),
		count(int(b.layered.Load()), "body", "bodies"), b.mostAlive.Load(), len(b.testLayer), count(tests, "per-test fixpoint", "per-test fixpoints"))
}

func (b *binary) calledIn(test *funcNode, seed *state) []*funcNode {
	var out []*funcNode
	for _, site := range b.p.template(test).calls {
		if site.dynamic || site.iface != nil {
			continue
		}
		for _, src := range site.callee {
			if src.obj == nil || src.obj.kind != objFunc {
				continue
			}
			if h := b.p.decls[src.obj.fn]; h != nil && h != test && b.linked[h.pkg] && !seed.reached(h) && !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

func (b *binary) build(l *layer) {
	if b.diagnostic != nil {
		b.diagnostic.activeLayerBuilds.Add(1)
		defer b.diagnostic.activeLayerBuilds.Add(-1)
	}
	defer func() {
		if r := recover(); r != nil {
			l.failed = r
			panic(r)
		}
	}()
	seed := b.seed()
	s := newState(b, seed)
	s.candidates = true
	s.activate(l.helper)
	s.solve()
	reads := b.readsOn(s, s.order)
	var stale []*funcNode
	for _, fn := range seed.reachable() {
		if !b.seedReads[fn].stands(s) {
			stale = append(stale, fn)
		}
	}
	maps.Copy(reads, b.readsOn(s, stale))
	l.state, l.reads = s, reads
	b.layered.Add(int64(len(s.order)))
	alive := b.alive.Add(1)
	for most := b.mostAlive.Load(); alive > most && !b.mostAlive.CompareAndSwap(most, alive); most = b.mostAlive.Load() {
	}
	b.diagnostic.layerBuilt(l)
}

func (b *binary) release(l *layer) {
	if l.left.Add(-1) == 0 {
		l.state, l.reads = nil, nil
		b.alive.Add(-1)
		b.diagnostic.layerReleased(l.name)
	}
}

func (b *binary) seedHiddenBubble(site *callSite) string {
	b.hidden.Lock()
	defer b.hidden.Unlock()
	seed := b.seed()
	if b.seedHidden == nil {
		b.seedHidden = map[*callSite]string{}
		var uses []valueUse
		var starts []*types.Func
		for _, fn := range seed.reachable() {
			t := b.p.template(fn)
			uses = append(uses, t.uses...)
			starts = append(starts, t.starts...)
		}
		b.seedIndex = newSigIndex(uses, starts)
	}
	c, ok := b.seedHidden[site]
	if !ok {
		c = seed.hiddenBubble(site, b.seedIndex)
		b.seedHidden[site] = c
	}
	return c
}

func (b *binary) sharedRead() reached {
	seed := b.seed()
	read := newReader(seed)
	read.bin = b
	return read.reachOf(nil, seed.reachable())
}

func (b *binary) bubbleSigs() []bubbleSig {
	s, p := b.state, b.p
	var sigs []bubbleSig
	type sigBody struct {
		sig  *types.Signature
		body *funcNode
	}
	var uses []sigBody
	seenUse := map[sigBody]bool{}
	for _, fn := range s.order {
		t := p.template(fn)
		for _, start := range t.starts {
			sig := start.Type().(*types.Signature)
			if !slices.ContainsFunc(sigs, func(have bubbleSig) bool { return types.Identical(have.sig, sig) }) {
				sigs = append(sigs, bubbleSig{sig: sig, desc: "testing/synctest." + start.Name()})
			}
		}
		for _, use := range t.uses {
			for _, body := range s.useBodies(use) {
				if sb := (sigBody{use.sig, body}); use.sig != nil && !seenUse[sb] {
					seenUse[sb] = true
					uses = append(uses, sb)
				}
			}
		}
	}
	pred := map[*funcNode][]*funcNode{}
	seen := map[*funcNode]bool{}
	queue := slices.Clone(s.order)
	for _, fn := range queue {
		seen[fn] = true
	}
	var starters []*funcNode
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		t := p.template(fn)
		starts := len(t.starts) > 0
		next := func(to *funcNode) {
			pred[to] = append(pred[to], fn)
			if !seen[to] {
				seen[to] = true
				queue = append(queue, to)
			}
		}
		visit := func(o *object) {
			switch {
			case o.kind == objFunc && isSynctestStart(o.fn):
				starts = true
			case o.kind == objFunc:
				if body := p.decls[o.fn]; body != nil {
					next(body)
				}
			case o.kind == objLit:
				next(o.lit)
			}
		}
		for _, use := range t.uses {
			for _, body := range s.useBodies(use) {
				next(body)
			}
		}
		for _, site := range t.calls {
			for _, src := range site.callee {
				if src.obj != nil {
					visit(src.obj)
				}
			}
			for _, o := range s.siteCallees(site) {
				visit(o)
			}
		}
		for _, to := range b.succ[fn] {
			next(to)
		}
		if starts {
			starters = append(starters, fn)
		}
	}
	reaches := map[*funcNode]bool{}
	for len(starters) > 0 {
		fn := starters[len(starters)-1]
		starters = starters[:len(starters)-1]
		if !reaches[fn] {
			reaches[fn] = true
			starters = append(starters, pred[fn]...)
		}
	}
	slices.SortFunc(uses, func(x, y sigBody) int { return x.body.id - y.body.id })
	first := len(sigs)
	for _, use := range uses {
		if !reaches[use.body] {
			continue
		}
		if !slices.ContainsFunc(sigs[first:], func(have bubbleSig) bool { return types.Identical(have.sig, use.sig) }) {
			sigs = append(sigs, bubbleSig{sig: use.sig, desc: use.body.name(p.fset)})
		}
	}
	return sigs
}

func hiddenBySig(sigs []bubbleSig, site *callSite) string {
	sig := calleeSig(site)
	if sig == nil {
		return ""
	}
	for _, have := range sigs {
		if types.Identical(have.sig, sig) {
			return have.desc
		}
	}
	return ""
}

// unlinked is a package of fn that the binary does not link, or nil: fn's own, or one whose types
// fn, or the instance fn is nested in, takes. The program holds a package's test variant
// beside the package, so an instance of a generic function of a package every binary links can
// take a type of a variant that this binary does not link.
func (b *binary) unlinked(fn *funcNode) *typedPkg {
	for n := fn; n != nil; n = n.outer {
		if !b.linked[n.pkg] {
			return n.pkg
		}
		for _, t := range n.takes {
			if !b.linked[t] {
				return t
			}
		}
	}
	return nil
}

// conversions is each conversion to an interface in a body the binary's widened fixpoint (wide)
// reaches, and each conversion it made of a dynamic type to an interface outside the repository.
func (b *binary) conversions() []conversion {
	var convs []conversion
	for _, fn := range b.wide.reachable() {
		convs = append(convs, b.p.template(fn).convs...)
	}
	return append(append(convs, b.state.retyped...), b.wide.retyped...)
}

type convertedGroup struct {
	iface types.Type
	typs  []types.Type
	taken bool
}

// convertedTo groups the types of convs by the interface each is converted to, in the order convs
// first names each interface.
func convertedTo(convs []conversion) []*convertedGroup {
	var byIface typeutil.Map
	byIface.SetHasher(typeutil.MakeHasher())
	var groups []*convertedGroup
	for _, c := range convs {
		g, _ := byIface.At(c.iface).(*convertedGroup)
		if g == nil {
			g = &convertedGroup{iface: c.iface}
			byIface.Set(c.iface, g)
			groups = append(groups, g)
		}
		g.typs = append(g.typs, c.typ)
	}
	return groups
}

func (b *binary) seed() *state {
	if b.seedState != nil {
		return b.seedState
	}
	if b.diagnostic != nil {
		b.diagnostic.captureBinary(b, "before-seed")
		b.diagnostic.snapshot("before-seed", 0, b)
	}
	p := b.p
	seed := newState(b, nil)
	seed.candidates = true
	held := b.held()
	b.diagnostic.boundary("after-seed-held", b)
	for _, t := range b.pkgs {
		scope := t.types.Scope()
		for _, name := range scope.Names() {
			v, ok := scope.Lookup(name).(*types.Var)
			if !ok {
				continue
			}
			if n := p.varNodeOf(v); n != nil {
				for _, o := range b.wide.objects(n) {
					seed.add(n, o)
				}
			}
		}
	}
	for _, f := range held.fields {
		if n := p.varNodeOf(f); n != nil {
			for _, o := range b.wide.objects(n) {
				seed.add(n, o)
			}
		}
	}
	for _, t := range held.elems {
		if n := p.elemNodeOf(t); n != nil {
			for _, o := range b.wide.objects(n) {
				seed.add(n, o)
			}
		}
	}
	for _, n := range held.referred {
		for _, o := range b.wide.objects(n) {
			seed.add(n, o)
		}
	}
	seed.placed = b.placedObjects()
	if b.diagnostic != nil {
		b.diagnostic.owner("seed_under_construction", "single owner before checkSeed; no state pointer retained", daemonStateCounts(seed))
		b.diagnostic.boundary("before-checkSeed", b)
	}
	b.checkSeed(seed)
	if b.diagnostic != nil {
		b.diagnostic.owner("seed_under_construction", "single owner after checkSeed; historical counters only", daemonStateCounts(seed))
	}
	b.diagnostic.boundary("after-checkSeed", b)
	for _, fn := range b.wide.reachable() {
		for _, c := range p.template(fn).convs {
			if held.holdsInterface(c.iface) && !p.repoInterface(c.iface) {
				seed.addRuntimeType(c.typ)
			}
		}
	}
	for _, c := range append(slices.Clone(b.state.retyped), b.wide.retyped...) {
		if held.holdsInterface(c.iface) {
			seed.addRuntimeType(c.typ)
		}
	}
	for _, root := range b.shared {
		seed.activate(root)
	}
	seed.settle()
	if b.diagnostic != nil {
		b.diagnostic.owner("seed_under_construction", "single owner after seed settle; historical counters only", daemonStateCounts(seed))
	}
	b.diagnostic.boundary("after-seed-settle-before-wide-release", b)
	b.seedState = seed
	b.wide = nil
	if b.diagnostic != nil {
		b.diagnostic.captureBinary(b, "after-seed-wide-released")
		b.diagnostic.snapshot("after-seed-wide-released", 0, b)
	}
	return seed
}

// checkSeed stops the run where the seed lacks an object that the binary's fixpoint holds at a
// shared location: a package-level variable of a repository package the binary links, and each
// field, element, map key and channel element of a type that a value in a shared location can
// have, through its declared type, through each dynamic type the binary's fixpoint holds there,
// and through each dynamic type a body it reaches converts to an interface assignable to one found
// so.
// It finds those locations by its own walk, not by held's, so a location held misses is caught. A
// test's or a layer's state starts on the seed and only adds to it, so it holds them too.
func (b *binary) checkSeed(seed *state) {
	p := b.p
	seenType := map[types.Type]bool{}
	seenNode := map[*node]bool{}
	var ifaces []types.Type
	var nodes []*node
	var pointers []place
	var addType func(t types.Type)
	addNode := func(n *node) {
		if n == nil || seenNode[n] {
			return
		}
		seenNode[n] = true
		nodes = append(nodes, n)
	}
	addElem := func(t types.Type) {
		addNode(p.elemNodeOf(p.intern(t)))
		addType(t)
	}
	addType = func(t types.Type) {
		if t == nil {
			return
		}
		if t = p.intern(t); seenType[t] {
			return
		}
		seenType[t] = true
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			pointers = append(pointers, p.pointerPlace(u.Elem()))
			addType(u.Elem())
		case *types.Struct:
			for i := range u.NumFields() {
				f := p.field(t, i)
				addNode(p.varNodeOf(f))
				addType(f.Type())
			}
		case *types.Slice:
			addElem(u.Elem())
		case *types.Array:
			addElem(u.Elem())
		case *types.Map:
			addElem(u.Key())
			addElem(u.Elem())
		case *types.Chan:
			addElem(u.Elem())
		case *types.Interface:
			ifaces = append(ifaces, t)
		}
	}
	for _, t := range b.pkgs {
		scope := t.types.Scope()
		for _, name := range scope.Names() {
			if v, ok := scope.Lookup(name).(*types.Var); ok {
				addNode(p.varNodeOf(v))
				addType(v.Type())
			}
		}
	}
	convs := convertedTo(b.conversions())
	for i, grew := 0, true; grew; {
		for ; i < len(nodes); i++ {
			for _, o := range b.wide.objects(nodes[i]) {
				if o.kind == objType {
					addType(o.typ)
				}
				for _, r := range p.referred(o) {
					addType(r.t)
					addNode(r.n)
				}
			}
		}
		grew = false
		for _, g := range convs {
			if !g.taken && assignableTo(g.iface, ifaces) {
				g.taken = true
				for _, typ := range g.typs {
					addType(typ)
				}
				grew = true
			}
		}
	}
	for _, n := range nodes {
		taken := n.v != nil && b.taken.vars[n.v]
		for _, o := range b.wide.objects(n) {
			if !seed.has(n, o) {
				defect("the seed of %s lacks %s at %s, which the binary's fixpoint holds there", b.id, p.objectText(o), p.nodeText(n))
			}
			if taken && !slices.Contains(seed.placed[varPlace(n.v)], o) {
				defect("the seed of %s lacks %s through the address of %s, which the binary's fixpoint holds there", b.id, p.objectText(o), p.nodeText(n))
			}
		}
	}
	for _, pl := range pointers {
		for _, n := range b.takenAt(pl) {
			for _, o := range b.wide.objects(n) {
				if !slices.Contains(seed.placed[pl], o) {
					defect("the seed of %s lacks %s through a %s, which the binary's fixpoint holds at %s", b.id, p.objectText(o), p.placeText(pl), p.nodeText(n))
				}
			}
		}
	}
}

// held is the shared package state of the binary: the types of the package-level variables of
// the repository packages it links, their fields and elements, and the fields and elements of each
// dynamic type the binary's fixpoint holds in one of those locations or converts, in a body it
// reaches, to an interface assignable to one those locations have, closed over. A conversion to an interface
// the repository does not declare, such as any, leaves no type tag in the location the value
// enters, so only the conversion names that dynamic type.
func (b *binary) held() *heldTypes {
	if b.heldState != nil {
		return b.heldState
	}
	h := &heldTypes{p: b.p}
	var nodes []*node
	for _, t := range b.pkgs {
		scope := t.types.Scope()
		for _, name := range scope.Names() {
			if v, ok := scope.Lookup(name).(*types.Var); ok {
				h.add(v.Type())
				if n := b.p.varNodeOf(v); n != nil {
					nodes = append(nodes, n)
				}
			}
		}
	}
	convs := convertedTo(b.conversions())
	referred := map[*node]bool{}
	fields, elems := 0, 0
	for {
		for ; fields < len(h.fields); fields++ {
			if n := b.p.varNodeOf(h.fields[fields]); n != nil {
				nodes = append(nodes, n)
			}
		}
		for ; elems < len(h.elems); elems++ {
			if n := b.p.elemNodeOf(h.elems[elems]); n != nil {
				nodes = append(nodes, n)
			}
		}
		grew := false
		for _, g := range convs {
			if !g.taken && assignableTo(g.iface, h.all) {
				g.taken = true
				for _, typ := range g.typs {
					h.add(typ)
				}
				grew = true
			}
		}
		if len(nodes) == 0 && !grew {
			break
		}
		batch := nodes
		nodes = nil
		for _, n := range batch {
			for _, o := range b.wide.objects(n) {
				if o.kind == objType {
					h.add(o.typ)
				}
				for _, r := range b.p.referred(o) {
					h.add(r.t)
					if r.n != nil && !referred[r.n] {
						referred[r.n] = true
						h.referred = append(h.referred, r.n)
						nodes = append(nodes, r.n)
					}
				}
			}
		}
	}
	b.heldState = h
	return h
}

// takenAt is each location of the binary whose address is taken that a read of pl can read: a
// variable or an element of pl's own, or, for a pointer, each one of the pointer's element type.
func (b *binary) takenAt(pl place) []*node {
	var out []*node
	for _, v := range b.takenVars() {
		if n := b.p.varNodeOf(v); n != nil && slices.Contains(b.wide.placesOf(n), pl) {
			out = append(out, n)
		}
	}
	for _, t := range b.takenElems() {
		if n := b.p.elemNodeOf(t); n != nil && slices.Contains(b.wide.placesOf(n), pl) {
			out = append(out, n)
		}
	}
	return out
}

// placedObjects is, for each place of shared package state a read through an address the walk
// cannot follow can read, the objects the binary's fixpoint holds in the locations whose address is
// taken there: an address-taken variable, field or element of the shared state (sharedState), and
// the target of a pointer of a type a shared location has. A test's own fixpoint reads them at
// such a read, since another test can have written them there.
func (b *binary) placedObjects() map[place][]*object {
	want := maps.Clone(b.sharedState())
	for _, pl := range b.held().pointers {
		want[pl] = true
	}
	placed := map[place][]*object{}
	add := func(n *node) {
		if n == nil {
			return
		}
		objs := b.wide.objects(n)
		for _, pl := range b.wide.placesOf(n) {
			if !want[pl] {
				continue
			}
			for _, o := range objs {
				if !slices.Contains(placed[pl], o) {
					placed[pl] = append(placed[pl], o)
				}
			}
		}
	}
	for _, v := range b.takenVars() {
		add(b.p.varNodeOf(v))
	}
	for _, t := range b.takenElems() {
		add(b.p.elemNodeOf(t))
	}
	return placed
}

func (b *binary) takenVars() []*types.Var {
	vars := slices.Collect(maps.Keys(b.taken.vars))
	slices.SortFunc(vars, func(x, y *types.Var) int {
		return cmp.Or(strings.Compare(b.p.fset.Position(x.Pos()).String(), b.p.fset.Position(y.Pos()).String()), strings.Compare(x.Name(), y.Name()))
	})
	return vars
}

func (b *binary) takenElems() []types.Type {
	elems := slices.Collect(maps.Keys(b.taken.elems))
	slices.SortFunc(elems, func(x, y types.Type) int { return strings.Compare(typeText(x), typeText(y)) })
	return elems
}

func (b *binary) sharedPlaces(places map[place]bool) map[place]bool {
	state := b.sharedState()
	shared := map[place]bool{}
	for pl := range places {
		if pl.kind == placePointer || state[pl] {
			shared[pl] = true
		}
	}
	return shared
}

// sharedState is each address-taken place of the binary's shared package state: a package-level
// variable of a package it links, a field and an element of a type held there, and a variable a
// closure held there captured.
func (b *binary) sharedState() map[place]bool {
	if b.statePlaces == nil {
		held := b.held()
		b.statePlaces = map[place]bool{}
		fields := map[*types.Var]bool{}
		for _, f := range held.fields {
			fields[f] = true
		}
		for v := range b.taken.vars {
			if fields[v] || (!v.IsField() && v.Pkg() != nil && v.Parent() == v.Pkg().Scope() && b.linked[b.p.repo[v.Pkg()]]) {
				b.statePlaces[varPlace(v)] = true
			}
		}
		for _, t := range held.elems {
			b.statePlaces[place{kind: placeElement, t: t}] = true
		}
		for _, n := range held.referred {
			if n.v != nil && b.taken.vars[n.v] {
				b.statePlaces[varPlace(n.v)] = true
			}
		}
	}
	return b.statePlaces
}

func (b *binary) couldHoldSocket(t types.Type) bool {
	if !b.p.carriesSocket(t) {
		return false
	}
	t = b.p.intern(t)
	b.holdersMu.RLock()
	holds, ok := b.holders[t]
	b.holdersMu.RUnlock()
	if ok {
		return holds
	}
	if iface, ok := t.Underlying().(*types.Interface); ok {
		holds = slices.ContainsFunc(b.sockets, func(st types.Type) bool { return types.Implements(st, iface) })
	} else {
		holds = slices.ContainsFunc(b.sockets, func(st types.Type) bool { return types.Identical(st, t) })
	}
	b.holdersMu.Lock()
	b.holders[t] = holds
	b.holdersMu.Unlock()
	return holds
}

func (b *binary) noCallee() int {
	n := 0
	for _, fn := range b.state.order {
		for _, site := range b.p.template(fn).calls {
			if b.state.noCallable(site) {
				n++
			}
		}
	}
	return n
}

// refines is whether a test's own fixpoint follows its walk: where the walk starts a bubble, gives a
// finding or reaches a call that does not resolve, or reaches a call that a candidate could make
// start a bubble or reach NATS.
func (b *binary) refines(found reached, finding bool, bodies []*funcNode, logicNATS bool) bool {
	return found.bubbles || finding || len(found.unresolved) > 0 || b.needsOwnFixpoint(bodies, logicNATS)
}

func (b *binary) needsOwnFixpoint(bodies []*funcNode, logicNATS bool) bool {
	b.eligibleMu.Lock()
	defer b.eligibleMu.Unlock()
	if b.eligible == nil {
		b.eligible = map[*funcNode]bool{}
	}
	for _, fn := range bodies {
		needs, ok := b.eligible[fn]
		if !ok {
			needs = b.holdsEligible(fn, logicNATS)
			b.eligible[fn] = needs
		}
		if needs {
			return true
		}
	}
	return false
}

func (b *binary) holdsEligible(fn *funcNode, logicNATS bool) bool {
	for _, site := range b.p.template(fn).calls {
		switch {
		case site.iface != nil:
			if (logicNATS && b.p.repoInterface(site.iface)) || b.startClosure().methodStarts(site.iface, site.method) {
				return true
			}
		case site.dynamic:
			if b.zeroCallee(site) {
				continue
			}
			if logicNATS {
				return true
			}
			if sig := calleeSig(site); sig != nil && b.startClosure().sigStarts(sig) {
				return true
			}
		}
	}
	return false
}

type ifaceMethod struct {
	iface types.Type
	m     *types.Func
}

type startEdges struct {
	direct  bool
	bodies  []*funcNode
	sigs    []*types.Signature
	methods []ifaceMethod
}

type startClosure struct {
	p         *program
	starts    map[*funcNode]bool
	bySig     typeutil.Map
	synctest  []*types.Signature
	converted []types.Type
	sigMemo   typeutil.Map
	methMemo  map[ifaceMethod]bool
}

func (b *binary) startClosure() *startClosure {
	if b.startsState != nil {
		return b.startsState
	}
	p := b.p
	c := &startClosure{p: p, starts: map[*funcNode]bool{}}
	c.bySig.SetHasher(typeutil.MakeHasher())
	edges := map[*funcNode]*startEdges{}
	var bodies []*funcNode
	var seenType typeutil.Map
	seenType.SetHasher(typeutil.MakeHasher())
	for _, fn := range p.bodies {
		if b.unlinked(fn) != nil {
			continue
		}
		bodies = append(bodies, fn)
		t := p.template(fn)
		e := &startEdges{direct: len(t.starts) > 0}
		edges[fn] = e
		for _, start := range t.starts {
			c.synctest = append(c.synctest, start.Type().(*types.Signature))
		}
		object := func(o *object) {
			switch {
			case o.kind == objFunc && isSynctestStart(o.fn):
				e.direct = true
			case o.kind == objFunc:
				if body := p.decls[o.fn]; body != nil {
					e.bodies = append(e.bodies, body)
				}
			case o.kind == objLit:
				e.bodies = append(e.bodies, o.lit)
			}
		}
		funcType := func(t types.Type) {
			if sig, ok := t.Underlying().(*types.Signature); ok {
				e.sigs = append(e.sigs, withoutRecv(sig))
			}
		}
		for _, use := range t.uses {
			var body *funcNode
			if use.src.obj != nil {
				body = p.bodyOf(use.src.obj)
			}
			if body != nil {
				e.bodies = append(e.bodies, body)
			}
			if use.sig == nil {
				continue
			}
			cands, _ := c.bySig.At(use.sig).(*sigCandidates)
			if cands == nil {
				cands = &sigCandidates{}
				c.bySig.Set(use.sig, cands)
			}
			if body != nil {
				cands.bodies = append(cands.bodies, body)
			}
		}
		for _, site := range t.calls {
			for _, src := range site.callee {
				if src.obj != nil {
					object(src.obj)
				}
			}
			if sig := calleeSig(site); site.dynamic && sig != nil {
				e.sigs = append(e.sigs, sig)
			}
			if site.iface != nil {
				e.methods = append(e.methods, ifaceMethod{site.iface, site.method})
			}
			for i, at := range site.argTypes {
				funcType(at)
				if el := site.argElems[i]; el != nil {
					funcType(el.typ)
				}
				for _, src := range site.args[i] {
					if src.obj != nil {
						object(src.obj)
					}
				}
			}
		}
		for _, src := range t.escapes {
			if src.obj != nil {
				object(src.obj)
			} else {
				funcType(src.node.typ)
			}
		}
		for _, conv := range t.convs {
			if seenType.At(conv.typ) == nil {
				seenType.Set(conv.typ, true)
				c.converted = append(c.converted, conv.typ)
			}
			for _, ct := range []types.Type{conv.typ, types.NewPointer(conv.typ)} {
				methods := p.prog.MethodSets.MethodSet(ct)
				for i := range methods.Len() {
					if body := p.methodBody(ct, methods.At(i).Obj().(*types.Func), fn.pkg).body; body != nil {
						e.bodies = append(e.bodies, body)
					}
				}
			}
		}
	}
	for _, fn := range bodies {
		if edges[fn].direct {
			c.starts[fn] = true
		}
	}
	for changed := true; changed; {
		changed = false
		c.sigMemo = typeutil.Map{}
		c.sigMemo.SetHasher(typeutil.MakeHasher())
		c.methMemo = map[ifaceMethod]bool{}
		for _, fn := range bodies {
			if c.starts[fn] {
				continue
			}
			e := edges[fn]
			if slices.ContainsFunc(e.bodies, func(n *funcNode) bool { return c.starts[n] }) ||
				slices.ContainsFunc(e.sigs, c.sigStarts) ||
				slices.ContainsFunc(e.methods, func(im ifaceMethod) bool { return c.methodStarts(im.iface, im.m) }) {
				c.starts[fn] = true
				changed = true
			}
		}
	}
	b.startsState = c
	return c
}

func (c *startClosure) sigStarts(sig *types.Signature) bool {
	if known, ok := c.sigMemo.At(sig).(bool); ok {
		return known
	}
	starts := slices.ContainsFunc(c.synctest, func(s *types.Signature) bool { return types.Identical(s, sig) })
	if !starts {
		if cands, _ := c.bySig.At(sig).(*sigCandidates); cands != nil {
			starts = slices.ContainsFunc(cands.bodies, func(n *funcNode) bool { return c.starts[n] }) ||
				slices.ContainsFunc(cands.methods, func(im ifaceMethod) bool { return c.methodStarts(im.iface, im.m) })
		}
	}
	c.sigMemo.Set(sig, starts)
	return starts
}

type sigCandidates struct {
	bodies  []*funcNode
	methods []ifaceMethod
}

func (c *startClosure) methodStarts(iface types.Type, m *types.Func) bool {
	key := ifaceMethod{c.p.intern(iface), m}
	if known, ok := c.methMemo[key]; ok {
		return known
	}
	c.methMemo[key] = false
	it, ok := iface.Underlying().(*types.Interface)
	starts := false
	for _, t := range c.converted {
		if starts || !ok || !types.Implements(t, it) {
			continue
		}
		if body := c.p.methodBody(t, m, nil).body; body != nil {
			starts = c.starts[body]
		}
	}
	c.methMemo[key] = starts
	return starts
}

// zeroLocations is what decides which repository fields and package-level variables hold only their
// zero value in every run of the binary: the locations some body writes, and the fields a value
// that leaves the walk can reach.
type zeroLocations struct {
	written map[*node]bool
	escaped map[*types.Var]bool
}

// findZero reads, before the binary's fixpoint settles, which locations a run of the binary can
// write: each body the solved fixpoint reaches, and each body a candidate by signature of a call it
// holds with no callee, or one the walk cannot see, reaches, closed over their calls. Its state
// files those candidates before any call is known to call nothing, so it holds every writer, and
// is dropped.
func (b *binary) findZero() {
	ws := b.candidateState()
	if b.diagnostic != nil {
		b.diagnostic.owner("zero_candidate_state", "temporary candidate delta on binary_state; historical counters, not retained state", daemonStateCounts(ws))
		b.diagnostic.boundary("zero-candidate-settled", b)
	}
	z := &zeroLocations{written: map[*node]bool{}, escaped: map[*types.Var]bool{}}
	for _, s := range []*state{b.state, ws} {
		for n := range s.flowedInto {
			z.written[n] = true
		}
		for n := range s.held {
			z.written[n] = true
		}
	}
	seen := map[types.Type]bool{}
	for _, fn := range append(slices.Clone(b.state.order), ws.order...) {
		b.escapes(fn, func(t types.Type) { b.reachedFields(t, seen, z.escaped) })
	}
	b.zero = z
}

// escapes calls leave with the type of each value fn's body hands where the walk cannot follow what
// is done to it: a value converted to an interface, which reflection or code outside the
// repository can take apart; a value converted to or from unsafe.Pointer; and each argument of a
// call of code outside the repository, of a method of an interface the repository does not
// declare, or of a function value.
func (b *binary) escapes(fn *funcNode, leave func(types.Type)) {
	if fn.fn == nil {
		return
	}
	for _, block := range fn.fn.Blocks {
		for _, instr := range block.Instrs {
			switch x := instr.(type) {
			case *ssa.MakeInterface:
				leave(x.X.Type())
			case *ssa.Convert:
				if unsafePointer(x.Type()) || unsafePointer(x.X.Type()) {
					leave(x.X.Type())
					leave(x.Type())
				}
			case ssa.CallInstruction:
				call := x.Common()
				switch {
				case call.IsInvoke():
					if b.p.repoInterface(call.Value.Type()) {
						continue
					}
				case call.StaticCallee() != nil:
					if b.p.inRepoFunc(call.StaticCallee()) {
						continue
					}
				}
				for _, arg := range call.Args {
					leave(arg.Type())
				}
			}
		}
	}
}

func unsafePointer(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Kind() == types.UnsafePointer
}

// reachedFields adds to out each field of a struct a value of t holds, through pointers, struct
// fields and containers.
func (b *binary) reachedFields(t types.Type, seen map[types.Type]bool, out map[*types.Var]bool) {
	if t == nil {
		return
	}
	key := b.p.intern(t)
	if seen[key] {
		return
	}
	seen[key] = true
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		b.reachedFields(u.Elem(), seen, out)
	case *types.Struct:
		for i := range u.NumFields() {
			out[b.p.field(t, i)] = true
			b.reachedFields(u.Field(i).Type(), seen, out)
		}
	case *types.Array:
		b.reachedFields(u.Elem(), seen, out)
	case *types.Slice:
		b.reachedFields(u.Elem(), seen, out)
	case *types.Map:
		b.reachedFields(u.Key(), seen, out)
		b.reachedFields(u.Elem(), seen, out)
	case *types.Chan:
		b.reachedFields(u.Elem(), seen, out)
	}
}

// zeroVar is whether v, a field or package-level variable of a repository package, holds only its
// zero value in every run of the binary: no body a run can reach writes it, its address is not
// taken, and, for a field, no value that leaves the walk reaches it.
func (b *binary) zeroVar(v *types.Var) bool {
	if b.zero == nil || !b.p.inRepo(v.Pkg()) || b.taken.vars[v] {
		return false
	}
	n := b.p.varNodeOf(v)
	return n != nil && !b.zero.written[n] && (!v.IsField() || !b.zero.escaped[v])
}

// zeroCallee is whether each value site's callee can hold is read from a location zeroVar finds
// holds only its zero value, so the call calls nothing.
func (b *binary) zeroCallee(site *callSite) bool {
	if b.zero == nil || site.iface != nil || len(site.callee) == 0 {
		return false
	}
	for _, src := range site.callee {
		if src.obj != nil {
			return false
		}
		v := b.p.readVar(src.node)
		if v == nil || !b.zeroVar(v) {
			return false
		}
	}
	return true
}

// candidateState is a state on the binary's fixpoint that files a candidate for each call it holds
// with no callee, or with one the walk cannot see, from the values each body it reaches uses, enters
// each with the call's arguments, and settles, closed over their calls: what a run of the binary can
// leave in a location, where the binary's own fixpoint, which takes no candidates, enters no such
// writer.
func (b *binary) candidateState() *state {
	s := newState(b, b.state)
	s.candidates = true
	for _, fn := range b.state.order {
		for _, use := range b.p.template(fn).uses {
			s.addValueUse(use)
		}
	}
	s.settle()
	return s
}
