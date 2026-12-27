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
	paths     map[string]bool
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

	originalWrites *originalWriteView

	zero        *zeroLocations
	wide        *state
	statePlaces map[place]bool
	countedMu   sync.RWMutex
	counted     map[countedCall]string
	hidden      sync.Mutex
	seedIndex   *sigIndex
	seedHidden  map[*callSite]string
	holdersMu   sync.RWMutex
	holders     map[types.Type]bool
	startsState *startClosure
	eligibleMu  sync.Mutex
	eligible    map[*funcNode]bool
	seedReads   *baseReads
	layers      []*layer
	testLayer   map[*funcNode]*layer
	layered     atomic.Int64
	alive       atomic.Int64
	mostAlive   atomic.Int64
	reused      atomic.Int64
	reread      atomic.Int64
}

type baseReads struct {
	bodies  []*funcNode
	at      map[*funcNode]int
	reads   []*bodyRead
	owes    []bool
	nodes   map[*node][]int
	sites   map[*callSite][]int
	holders map[*funcNode][]int
}

func (r *baseReads) dueIn(s *state) []bool {
	due := r.touchedIn(s)
	for i, owes := range r.owes {
		due[i] = due[i] || owes
	}
	return due
}

func (r *baseReads) touchedIn(s *state) []bool {
	touched := make([]bool, len(r.bodies))
	mark := func(bodies []int) {
		for _, i := range bodies {
			touched[i] = true
		}
	}
	for c := range s.cells.each {
		if len(c.held) > 0 || len(c.shares) > 0 {
			mark(r.nodes[c.n])
		}
	}
	for site := range s.callees {
		mark(r.sites[site])
	}
	for holder := range s.handed {
		mark(r.holders[holder])
	}
	return touched
}

type layer struct {
	helper *funcNode
	built  sync.Once
	state  *state
	reads  *baseReads
	failed any
	left   atomic.Int64
}

type bubbleSig struct {
	sig  *types.Signature
	desc string
}

func (p *program) newBinary(importPath string, deps []string) *binary {
	b := &binary{
		p:       p,
		id:      importPath + ".test",
		testIDs: testVariants(importPath),
		linked:  map[*typedPkg]bool{},
		paths:   map[string]bool{},
		taken:   addresses{vars: map[*types.Var]bool{}, elems: map[types.Type]bool{}},
		holders: map[types.Type]bool{},
		counted: map[countedCall]string{},
	}
	for _, id := range append(slices.Clone(b.testIDs), deps...) {
		if t := p.l.typed[id]; t != nil && t.types != nil {
			b.linked[t] = true
			b.paths[t.types.Path()] = true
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
	b.state.solve()
	b.findZero()
	b.state.settle()
	b.state.freeze()
	b.wide = b.candidateState()
	b.succ = b.state.next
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
	base, reads := b.seed(), []*baseReads{b.seedReads}
	l := b.testLayer[test]
	if l != nil {
		l.built.Do(func() { b.build(l) })
		if l.failed != nil {
			panic(l.failed)
		}
		base, reads = l.state, []*baseReads{l.reads, b.seedReads}
		defer b.release(l)
	}
	s := newState(b, base)
	s.candidates = true
	if b.seedReads != nil {
		s.settled = reads
	}
	s.activate(test)
	s.settle()
	read := newReader(s)
	read.bin = b
	for _, from := range s.settled {
		read.memos = append(read.memos, standing{from, from.touchedIn(s)})
	}
	found := read.reachOf(test, s.reachable())
	b.reused.Add(read.reused.Load())
	b.reread.Add(read.made.Load())
	return found
}

func (b *binary) prepareTestFixpoints() {
	seed := b.seed()
	b.sharedState()
	if b.seedReads == nil {
		b.seedReads = b.readsOn(seed, seed.reachable())
	}
	b.releaseOriginal()
}

func (b *binary) releaseOriginal() {
	if b.originalWrites != nil {
		return
	}
	view := &originalWriteView{p: b.p, bin: b, reach: map[*funcNode]bool{}, callees: map[*callSite][]*object{}}
	for _, fn := range b.p.altered {
		if !b.state.reached(fn) {
			continue
		}
		view.reach[fn] = true
		for _, site := range b.p.template(fn).calls {
			if callees := b.state.siteCallees(site); len(callees) > 0 {
				view.callees[site] = callees
			}
		}
	}
	b.originalWrites = view
	b.state, b.read = nil, nil
}

func (b *binary) readsOn(base *state, bodies []*funcNode) *baseReads {
	r := &baseReads{bodies: bodies, at: make(map[*funcNode]int, len(bodies)), reads: make([]*bodyRead, len(bodies)), owes: make([]bool, len(bodies)),
		nodes: map[*node][]int{}, sites: map[*callSite][]int{}, holders: map[*funcNode][]int{}}
	tracks := make([]*consulted, len(bodies))
	parallel(b.p.l.r, len(bodies), nil, func() struct{} { return struct{}{} }, func(_, i int, _ struct{}) {
		tracks[i] = newConsulted()
		view := &state{p: base.p, bin: b, parent: base, candidates: base.candidates, track: tracks[i]}
		r.reads[i] = newReader(view).body(bodies[i])
		for _, site := range b.p.template(bodies[i]).calls {
			r.owes[i] = view.owedAt(site).any() || r.owes[i]
		}
	})
	for i, fn := range bodies {
		r.at[fn] = i
		for n := range tracks[i].nodes {
			r.nodes[n] = append(r.nodes[n], i)
		}
		for site := range tracks[i].sites {
			r.sites[site] = append(r.sites[site], i)
		}
		for holder := range tracks[i].holders {
			r.holders[holder] = append(r.holders[holder], i)
		}
	}
	return r
}

func (b *binary) layer(tests []*funcNode) []int {
	seed := b.seed()
	inSeed := make([]bool, b.p.funcs+1)
	for _, fn := range seed.reachable() {
		inSeed[fn.id] = true
	}
	entered := map[*funcNode][]*funcNode{}
	takers := map[*funcNode][]int{}
	for i, test := range tests {
		for _, h := range b.certain(test, inSeed, entered) {
			takers[h] = append(takers[h], i)
		}
	}
	marks := make([]bool, b.p.funcs+1)
	sizes := map[*funcNode]int{}
	var shared []*funcNode
	for h, tests := range takers {
		if len(tests) < 2 {
			continue
		}
		reached := b.closure([]*funcNode{h}, marks, inSeed)
		for _, fn := range reached {
			marks[fn.id] = false
		}
		sizes[h] = len(reached)
		shared = append(shared, h)
	}
	byName := func(x, y *funcNode) int { return cmp.Or(strings.Compare(holderName(x), holderName(y)), x.id-y.id) }
	slices.SortFunc(shared, byName)
	picks := make([]*funcNode, len(tests))
	for {
		var best *funcNode
		most := 0
		shared = slices.DeleteFunc(shared, func(h *funcNode) bool {
			saved := -sizes[h]
			for _, i := range takers[h] {
				saved += max(0, sizes[h]-sizes[picks[i]])
			}
			if saved > most {
				best, most = h, saved
			}
			return saved <= 0
		})
		if best == nil {
			break
		}
		for _, i := range takers[best] {
			if sizes[best] > sizes[picks[i]] {
				picks[i] = best
			}
		}
	}
	var helpers []*funcNode
	for _, h := range picks {
		if h != nil && !slices.Contains(helpers, h) {
			helpers = append(helpers, h)
		}
	}
	slices.SortFunc(helpers, byName)
	byHelper := make(map[*funcNode]*layer, len(helpers))
	b.layers, b.testLayer = nil, map[*funcNode]*layer{}
	for _, h := range helpers {
		l := &layer{helper: h}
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
		return slices.Index(helpers, picks[x]) - slices.Index(helpers, picks[y])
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

func (b *binary) certain(test *funcNode, skip []bool, entered map[*funcNode][]*funcNode) []*funcNode {
	var out []*funcNode
	seen := map[*funcNode]bool{test: true}
	for queue := []*funcNode{test}; len(queue) > 0; {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		next, ok := entered[fn]
		if !ok {
			next = b.enteredBy(fn)
			entered[fn] = next
		}
		for _, h := range next {
			if !seen[h] && !skip[h.id] {
				seen[h] = true
				out, queue = append(out, h), append(queue, h)
			}
		}
	}
	return out
}

func (b *binary) enteredBy(fn *funcNode) []*funcNode {
	var out []*funcNode
	enters := func(o *object) bool {
		body := b.p.bodyOf(o)
		if body != nil && b.linked[body.pkg] && !slices.Contains(out, body) {
			out = append(out, body)
		}
		return body != nil
	}
	for _, site := range b.p.template(fn).calls {
		for _, callee := range site.callee {
			if callee.obj == nil || enters(callee.obj) || callee.obj.kind != objFunc {
				continue
			}
			for _, arg := range site.args {
				for _, handed := range arg {
					if handed.obj != nil {
						enters(handed.obj)
					}
				}
			}
		}
	}
	return out
}

func (b *binary) build(l *layer) {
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
	s.freeze()
	var bodies []*funcNode
	for i, touched := range b.seedReads.touchedIn(s) {
		if touched {
			bodies = append(bodies, b.seedReads.bodies[i])
		}
	}
	l.state, l.reads = s, b.readsOn(s, append(bodies, s.order...))
	b.layered.Add(int64(len(s.order)))
	alive := b.alive.Add(1)
	for most := b.mostAlive.Load(); alive > most && !b.mostAlive.CompareAndSwap(most, alive); most = b.mostAlive.Load() {
	}
}

func (b *binary) release(l *layer) {
	if l.left.Add(-1) == 0 {
		l.state, l.reads = nil, nil
		b.alive.Add(-1)
	}
}

func (b *binary) seedHiddenBubble(site *callSite) string {
	b.hidden.Lock()
	defer b.hidden.Unlock()
	seed := b.seed()
	if b.seedHidden == nil {
		b.seedHidden = map[*callSite]string{}
		b.seedIndex = b.p.sigIndexOf(seed.reachable())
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
	b.sharedState()
	b.releaseOriginal()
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
		for _, t := range n.hidden {
			if !b.paths[t.types.Path()] {
				return t
			}
		}
	}
	return nil
}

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
	p := b.p
	seed := newState(b, nil)
	seed.candidates = true
	held := b.held()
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
	b.checkSeed(seed)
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
	seed.freeze()
	b.seedState = seed
	b.wide = nil
	return seed
}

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
	takenAt := map[place][]*node{}
	for _, n := range b.takenNodes() {
		for _, pl := range b.placesOf(n) {
			takenAt[pl] = append(takenAt[pl], n)
		}
	}
	for _, pl := range pointers {
		for _, n := range takenAt[pl] {
			for _, o := range b.wide.objects(n) {
				if !slices.Contains(seed.placed[pl], o) {
					defect("the seed of %s lacks %s through a %s, which the binary's fixpoint holds at %s", b.id, p.objectText(o), p.placeText(pl), p.nodeText(n))
				}
			}
		}
	}
}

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

func (b *binary) takenNodes() []*node {
	var nodes []*node
	for _, v := range b.takenVars() {
		if n := b.p.varNodeOf(v); n != nil {
			nodes = append(nodes, n)
		}
	}
	for _, t := range b.takenElems() {
		if n := b.p.elemNodeOf(t); n != nil {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

func (b *binary) placedObjects() map[place][]*object {
	want := maps.Clone(b.sharedState())
	for _, pl := range b.held().pointers {
		want[pl] = true
	}
	placed := map[place][]*object{}
	for _, n := range b.takenNodes() {
		objs := b.wide.objects(n)
		for _, pl := range b.placesOf(n) {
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
	b         *binary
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
	c := &startClosure{b: b, starts: map[*funcNode]bool{}}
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
	key := ifaceMethod{c.b.p.intern(iface), m}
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
		if body := c.b.methodBody(t, m).body; body != nil {
			starts = c.starts[body]
		}
	}
	c.methMemo[key] = starts
	return starts
}

type zeroLocations struct {
	written map[*node]bool
	escaped map[*types.Var]bool
}

func (b *binary) findZero() {
	ws := b.candidateState()
	z := &zeroLocations{written: map[*node]bool{}, escaped: map[*types.Var]bool{}}
	for _, s := range []*state{b.state, ws} {
		for c := range s.cells.each {
			if c.flowedInto || len(c.held) > 0 {
				z.written[c.n] = true
			}
		}
	}
	seen := map[types.Type]bool{}
	for _, fn := range append(slices.Clone(b.state.order), ws.order...) {
		b.escapes(fn, func(t types.Type) { b.reachedFields(t, seen, z.escaped) })
	}
	b.zero = z
}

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

func (b *binary) zeroVar(v *types.Var) bool {
	if owner := b.p.ownerOf(v); owner.unnamed || owner.outside || b.zero == nil || b.taken.vars[v] {
		return false
	}
	n := b.p.varNodeOf(v)
	return n != nil && !b.zero.written[n] && (!v.IsField() || !b.zero.escaped[v])
}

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
