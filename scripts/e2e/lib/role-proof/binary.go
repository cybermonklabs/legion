//go:build ignore

package main

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// binary is one test binary's fixpoint: every body its tests, benchmarks, fuzz targets,
// examples, TestMain and its packages' initializers reach, solved once, and what each test's walk
// reads from it. Its facts come from the packages it links alone: taken, what they take the
// address of, and sockets, the socket types they declare.
type binary struct {
	p       *program
	id      string
	testIDs []string
	linked  map[*typedPkg]bool
	pkgs    []*typedPkg
	taken   addresses
	sockets []types.Type
	// shared are the bodies every test of the binary runs with: its TestMain and its packages'
	// init functions and variable initializers; common is what the call graph reaches from them.
	shared      []*funcNode
	common      []*funcNode
	inCommon    []bool
	walked      []bool
	roots       int
	state       *state
	read        *reader
	succ        map[*funcNode][]*funcNode
	seedState   *state
	heldState   *heldTypes
	statePlaces map[place]bool
	// hidden guards the seed's hidden-bubble verdicts, which the per-test fixpoints, running at
	// once, ask for: seedUses and seedStarts are what the seed's reach uses as values, and
	// seedHidden the verdict of each call asked about. holdersMu guards holders, the memo of
	// couldHoldSocket, which they ask too.
	hidden     sync.Mutex
	seedUses   []*funcNode
	seedStarts []*types.Func
	seedHidden map[*callSite]string
	holdersMu  sync.RWMutex
	holders    map[types.Type]bool
}

// bubbleSig is a signature through which a call that does not resolve may start a bubble the
// walk cannot see, and the function value of that signature that reaches testing/synctest's Test
// or Run.
type bubbleSig struct {
	sig  *types.Signature
	desc string
}

// newBinary solves one test binary from every body go test can start it at, with the facts of the
// packages it links, deps by the listing's ids.
func (p *program) newBinary(importPath string, deps []string) *binary {
	b := &binary{
		p:       p,
		id:      importPath + ".test",
		testIDs: []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"},
		linked:  map[*typedPkg]bool{},
		taken:   addresses{vars: map[*types.Var]bool{}, elems: map[types.Type]bool{}},
		holders: map[types.Type]bool{},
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
			if !strings.HasSuffix(p.fset.Position(f.Package).Filename, "_test.go") {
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
				case fn.Name.Name == "TestMain":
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
	b.succ = map[*funcNode][]*funcNode{}
	for from, tos := range b.state.edges {
		for to := range tos {
			b.succ[from] = append(b.succ[from], to)
		}
	}
	b.inCommon = make([]bool, p.funcs+1)
	b.walked = make([]bool, p.funcs+1)
	b.common = b.closure(b.shared, b.inCommon, nil)
	b.read = newReader(b.state)
	b.read.binary = true
	b.read.sigs = b.bubbleSigs()
	return b
}

// isRoot reports whether a declaration of a _test.go file is a body go test can start a binary
// at: a test, benchmark or fuzz target, which takes one parameter, an example, which takes none,
// or TestMain.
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

// testName reports whether a name is prefix alone or prefix followed by a character that is not a
// lower-case letter, as go test reads the names of tests.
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

// closure lists the bodies the binary's call graph reaches from the roots and not in skip,
// marking each in marked.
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

// walk reads a test's evidence from the bodies the binary's call graph reaches from the test and
// from the bodies every test of the binary runs with.
func (b *binary) walk(test *funcNode) reached {
	own := b.closure([]*funcNode{test}, b.walked, b.inCommon)
	for _, fn := range own {
		b.walked[fn.id] = false
	}
	return b.read.reachOf(test, append(own, b.common...))
}

// testFixpoint solves the test's own fixpoint on the binary's seed, walking candidates, and reads
// its evidence.
func (b *binary) testFixpoint(test *funcNode) reached {
	s := newState(b, b.seed())
	s.candidates = true
	s.activate(test)
	s.settle()
	read := newReader(s)
	read.bin = b
	return read.reachOf(test, s.reachable())
}

// prepareTestFixpoints builds, before the binary's per-test fixpoints run at once, what each of
// them reads and would otherwise fill on its first use: every body's template, the binary's seed,
// and the places of its shared package state.
func (b *binary) prepareTestFixpoints() {
	b.p.buildTemplates()
	b.seed()
	b.sharedPlaces(nil)
}

// seedHiddenBubble is the hidden-bubble verdict of a call that does not resolve, with the
// candidates of the binary's TestMain and initializer reach alone: what a binary-keyed finding
// takes them from, and what the base pass counts its key over (judgeTests).
func (b *binary) seedHiddenBubble(site *callSite) string {
	b.hidden.Lock()
	defer b.hidden.Unlock()
	seed := b.seed()
	if b.seedHidden == nil {
		b.seedHidden = map[*callSite]string{}
		for _, fn := range seed.reachable() {
			t := b.p.template(fn)
			b.seedUses = append(b.seedUses, t.uses...)
			b.seedStarts = append(b.seedStarts, t.starts...)
		}
	}
	c, ok := b.seedHidden[site]
	if !ok {
		c = seed.hiddenBubble(site, b.seedUses, b.seedStarts)
		b.seedHidden[site] = c
	}
	return c
}

// sharedRead reads the evidence of the binary's seed, the bodies every test of the binary runs
// with, which no test's own reach holds.
func (b *binary) sharedRead() reached {
	seed := b.seed()
	read := newReader(seed)
	read.bin = b
	return read.reachOf(nil, seed.reachable())
}

// bubbleSigs finds, in one pass back from the bodies that call or name testing/synctest's Test or
// Run, the bodies that reach one through their direct calls, the function values they name, the
// calls the binary's fixpoint resolved and its call graph's edges. A call that does not resolve
// may start a bubble the walk cannot see through the signature of Test or Run where the binary's
// reach names one as a value, and through that of each function its reach uses as a value that
// reaches one, named by the first such function.
func (b *binary) bubbleSigs() []bubbleSig {
	s, p := b.state, b.p
	var sigs []bubbleSig
	var uses []*funcNode
	seenUse := map[*funcNode]bool{}
	for _, fn := range s.order {
		t := p.template(fn)
		for _, start := range t.starts {
			sig := start.Type().(*types.Signature)
			if !slices.ContainsFunc(sigs, func(have bubbleSig) bool { return types.Identical(have.sig, sig) }) {
				sigs = append(sigs, bubbleSig{sig: sig, desc: "testing/synctest." + start.Name()})
			}
		}
		for _, use := range t.uses {
			if !seenUse[use] {
				seenUse[use] = true
				uses = append(uses, use)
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
			next(use)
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
	slices.SortFunc(uses, func(x, y *funcNode) int { return x.id - y.id })
	first := len(sigs)
	for _, use := range uses {
		if use.sig == nil || !reaches[use] {
			continue
		}
		sig := withoutRecv(use.sig)
		if !slices.ContainsFunc(sigs[first:], func(have bubbleSig) bool { return types.Identical(have.sig, sig) }) {
			sigs = append(sigs, bubbleSig{sig: sig, desc: use.name(p.fset)})
		}
	}
	return sigs
}

// hiddenBySig names the function value through which a call that does not resolve may start a
// bubble, by its callee's signature, or "": Test or Run first, as hiddenBubble names them.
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

// seed is what each per-test fixpoint of the binary starts from, built once. Another test or
// TestMain can leave a value in a package-level variable, so what a package-level variable holds,
// and what the fields, elements and keys of the values it holds hold, comes from the binary's
// fixpoint, and so do the types converted, in the binary's reach, to an interface declared outside
// the repository that such a value holds. On that, the seed reaches the bodies every test of the
// binary runs with.
func (b *binary) seed() *state {
	if b.seedState != nil {
		return b.seedState
	}
	p := b.p
	seed := newState(b, nil)
	seed.candidates = true
	held := b.held()
	for v, n := range p.vars {
		if v.IsField() || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() || !b.linked[p.repo[v.Pkg()]] {
			continue
		}
		for _, o := range b.state.objects(n) {
			seed.add(n, o)
		}
	}
	for _, f := range held.fields {
		if n := p.vars[f]; n != nil {
			for _, o := range b.state.objects(n) {
				seed.add(n, o)
			}
		}
	}
	for _, t := range held.elems {
		if n := p.elemNodeOf(t); n != nil {
			for _, o := range b.state.objects(n) {
				seed.add(n, o)
			}
		}
	}
	for _, fn := range b.state.order {
		for _, c := range p.template(fn).convs {
			if held.holdsInterface(c.iface) && !p.repoInterface(c.iface) {
				seed.addRuntimeType(c.typ)
			}
		}
	}
	for _, root := range b.shared {
		seed.activate(root)
	}
	seed.settle()
	b.seedState = seed
	return seed
}

// held is what the package-level variables of the binary's packages hold, through pointers,
// struct fields and containers, found once.
func (b *binary) held() *heldTypes {
	if b.heldState == nil {
		b.heldState = &heldTypes{p: b.p}
		for _, t := range b.pkgs {
			scope := t.types.Scope()
			for _, name := range scope.Names() {
				if v, ok := scope.Lookup(name).(*types.Var); ok {
					b.heldState.add(v.Type())
				}
			}
		}
	}
	return b.heldState
}

// sharedPlaces keeps, of places, those of shared package state, where code another test of the
// binary, or its TestMain, runs can leave a value: every pointer's target, since a read through a
// pointer names no target; an address-taken package-level variable of a package the binary
// links; and an address-taken field, and the elements and keys of a type, that its package-level
// variables hold, as the seed takes them.
func (b *binary) sharedPlaces(places map[place]bool) map[place]bool {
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
	}
	shared := map[place]bool{}
	for pl := range places {
		if pl.kind == placePointer || b.statePlaces[pl] {
			shared[pl] = true
		}
	}
	return shared
}

// couldHoldSocket reports whether a value of the type whose source the walk cannot see is a
// socket value in the binary: the type is an interface carriesSocket takes that a socket type of
// a package the binary links implements.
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
	}
	b.holdersMu.Lock()
	b.holders[t] = holds
	b.holdersMu.Unlock()
	return holds
}

// noCallee counts the calls of the binary's fixpoint that reach no callee, each a call through a
// function value or an interface the repository declares that holds no value the walk can see.
func (b *binary) noCallee() int {
	n := 0
	for _, fn := range b.state.order {
		for _, site := range b.p.template(fn).calls {
			if len(b.state.siteCallees(site)) == 0 {
				n++
			}
		}
	}
	return n
}
