//go:build ignore

package main

import (
	"go/types"
	"slices"
	"strings"
)

// state is one fixpoint over calls, stores and conversions together: what each node can hold,
// the bodies reached, the call graph, and the types converted to an interface. A test's state
// layers over its test binary's base state, which it reads and never writes, so the base is built
// once for every test of the binary.
type state struct {
	p      *program
	parent *state

	pts          map[*node]map[*object]bool
	reach        map[*funcNode]bool
	order        []*funcNode
	edges        map[*funcNode]map[*funcNode]bool
	copies       map[*node][]*node
	sites        map[*node][]*callSite
	recvSites    map[*node][]*callSite
	escs         map[*node][]escapeTo
	mvRecvs      map[*node][]methodValue
	ifaceSites   map[string][]*callSite
	mvals        map[string][]methodValue
	rtypes       map[string][]types.Type
	byMethod     map[string][]types.Type
	dispatched   map[siteObject]bool
	mvDispatched map[mvKey]bool
	callees      map[*callSite][]*object
	escaped      map[escapeKey]bool
	escapedVia   map[*callSite][]*funcNode
	madeCalls    map[*callSite][]*funcNode
	startsMemo   map[*funcNode]bool
	work         []pending
}

type pending struct {
	n *node
	o *object
}

type siteObject struct {
	site *callSite
	o    *object
}

type mvKey struct {
	n *node
	f *types.Func
}

// escapeTo is where a value leaves the repository: the body that hands it to code outside, the
// NATS call it hands it to, whose connections the NATS values that code passes it belong to, and
// the call of code outside it is handed to, whose function values made outside may call it.
type escapeTo struct {
	holder *funcNode
	call   *callSite
	via    *callSite
}

type escapeKey struct {
	fn        *funcNode
	call, via *callSite
}

func newState(p *program, parent *state) *state {
	return &state{
		p:            p,
		parent:       parent,
		pts:          map[*node]map[*object]bool{},
		reach:        map[*funcNode]bool{},
		edges:        map[*funcNode]map[*funcNode]bool{},
		copies:       map[*node][]*node{},
		sites:        map[*node][]*callSite{},
		recvSites:    map[*node][]*callSite{},
		escs:         map[*node][]escapeTo{},
		mvRecvs:      map[*node][]methodValue{},
		ifaceSites:   map[string][]*callSite{},
		mvals:        map[string][]methodValue{},
		rtypes:       map[string][]types.Type{},
		byMethod:     map[string][]types.Type{},
		dispatched:   map[siteObject]bool{},
		mvDispatched: map[mvKey]bool{},
		callees:      map[*callSite][]*object{},
		escaped:      map[escapeKey]bool{},
		escapedVia:   map[*callSite][]*funcNode{},
		madeCalls:    map[*callSite][]*funcNode{},
		startsMemo:   map[*funcNode]bool{},
	}
}

func (s *state) has(n *node, o *object) bool {
	for l := s; l != nil; l = l.parent {
		if l.pts[n][o] {
			return true
		}
	}
	return false
}

// objects lists what a node holds, the base's first.
func (s *state) objects(n *node) []*object {
	var out []*object
	if s.parent != nil {
		out = s.parent.objects(n)
	}
	for o := range s.pts[n] {
		out = append(out, o)
	}
	return out
}

func (s *state) sourceObjects(srcs []source) []*object {
	var out []*object
	for _, src := range srcs {
		if src.obj != nil {
			out = append(out, src.obj)
		} else {
			out = append(out, s.objects(src.node)...)
		}
	}
	return out
}

func (s *state) add(n *node, o *object) {
	if n == nil || s.has(n, o) {
		return
	}
	if s.pts[n] == nil {
		s.pts[n] = map[*object]bool{}
	}
	s.pts[n][o] = true
	s.work = append(s.work, pending{n, o})
}

func (s *state) addFlow(from source, to *node) {
	if to == nil {
		return
	}
	if from.obj != nil {
		s.add(to, from.obj)
		return
	}
	s.copies[from.node] = append(s.copies[from.node], to)
	for _, o := range s.objects(from.node) {
		s.add(to, o)
	}
}

func (s *state) reached(fn *funcNode) bool {
	for l := s; l != nil; l = l.parent {
		if l.reach[fn] {
			return true
		}
	}
	return false
}

// reachable lists every body reached, the base's first.
func (s *state) reachable() []*funcNode {
	if s.parent == nil {
		return s.order
	}
	return append(append([]*funcNode{}, s.parent.reachable()...), s.order...)
}

func (s *state) edge(from, to *funcNode) {
	for l := s; l != nil; l = l.parent {
		if l.edges[from][to] {
			return
		}
	}
	if s.edges[from] == nil {
		s.edges[from] = map[*funcNode]bool{}
	}
	s.edges[from][to] = true
}

func (s *state) successors(from *funcNode) []*funcNode {
	var out []*funcNode
	for l := s; l != nil; l = l.parent {
		for to := range l.edges[from] {
			out = append(out, to)
		}
	}
	return out
}

func (s *state) siteCallees(site *callSite) []*object {
	var out []*object
	for l := s; l != nil; l = l.parent {
		out = append(out, l.callees[site]...)
	}
	return out
}

// activate adds a body's template to the state, once.
func (s *state) activate(fn *funcNode) {
	if s.reached(fn) {
		return
	}
	s.reach[fn] = true
	s.order = append(s.order, fn)
	t := s.p.template(fn)
	for _, f := range t.flows {
		s.addFlow(f.from, f.to)
	}
	for _, site := range t.calls {
		s.addSite(site)
	}
	for _, c := range t.convs {
		s.addConversion(c, fn)
	}
	for _, mv := range t.mvals {
		s.addMethodValue(mv)
	}
	for _, src := range t.escapes {
		s.addEscape(src, escapeTo{holder: fn})
	}
}

// addSite applies a call to what its callee can be. A call through an interface's method also
// reaches that method of every type the reach converts to an interface and of every dynamic type
// its receiver holds.
func (s *state) addSite(site *callSite) {
	if site.iface != nil {
		name := site.method.Name()
		s.ifaceSites[name] = append(s.ifaceSites[name], site)
		for l := s; l != nil; l = l.parent {
			for _, t := range l.byMethod[name] {
				s.ifaceDispatch(site, t)
			}
		}
		for _, src := range site.recv {
			if src.obj != nil {
				if src.obj.kind == objType {
					s.ifaceDispatch(site, src.obj.typ)
				}
				continue
			}
			s.recvSites[src.node] = append(s.recvSites[src.node], site)
			for _, o := range s.objects(src.node) {
				if o.kind == objType {
					s.ifaceDispatch(site, o.typ)
				}
			}
		}
	}
	for _, src := range site.callee {
		if src.obj != nil {
			s.dispatch(site, src.obj)
			continue
		}
		s.sites[src.node] = append(s.sites[src.node], site)
		for _, o := range s.objects(src.node) {
			s.dispatch(site, o)
		}
	}
}

func (s *state) hasRuntimeType(t types.Type) bool {
	key := types.TypeString(t, nil)
	for l := s; l != nil; l = l.parent {
		for _, have := range l.rtypes[key] {
			if types.Identical(have, t) {
				return true
			}
		}
	}
	return false
}

// addRuntimeType makes a type one that interface calls and method values dispatch to: those of
// the name of each method in its method set.
func (s *state) addRuntimeType(t types.Type) {
	if s.hasRuntimeType(t) {
		return
	}
	key := types.TypeString(t, nil)
	s.rtypes[key] = append(s.rtypes[key], t)
	methods := types.NewMethodSet(t)
	for i := range methods.Len() {
		name := methods.At(i).Obj().Name()
		s.byMethod[name] = append(s.byMethod[name], t)
		for l := s; l != nil; l = l.parent {
			for _, site := range l.ifaceSites[name] {
				s.ifaceDispatch(site, t)
			}
			for _, mv := range l.mvals[name] {
				s.methodValueDispatch(mv, t)
			}
		}
	}
}

// addConversion makes a type converted to an interface a type interface calls dispatch to. Code
// outside the repository may call, on a value of an interface it declares, each method that
// interface names, on the converted value.
func (s *state) addConversion(c conversion, holder *funcNode) {
	s.addRuntimeType(c.typ)
	if s.p.repoInterface(c.iface) {
		return
	}
	iface, ok := c.iface.Underlying().(*types.Interface)
	if !ok {
		return
	}
	for i := range iface.NumMethods() {
		m := iface.Method(i)
		obj, _, _ := types.LookupFieldOrMethod(c.typ, true, m.Pkg(), m.Name())
		f, ok := obj.(*types.Func)
		if !ok {
			continue
		}
		s.bindReceiver(f, c.value)
		s.escape(s.p.funcObj(f), escapeTo{holder: holder})
	}
}

// bindReceiver gives a repository method's receiver the values it is called on, where the
// analysis follows its type.
func (s *state) bindReceiver(f *types.Func, recv []source) {
	body := s.p.decls[f.Origin()]
	if body == nil || body.sig == nil {
		return
	}
	r := body.sig.Recv()
	if r == nil || !s.p.tracked(r.Type()) {
		return
	}
	for _, src := range recv {
		s.addFlow(src, s.p.varNode(r))
	}
}

func (s *state) addMethodValue(mv methodValue) {
	name := mv.method.Name()
	s.mvals[name] = append(s.mvals[name], mv)
	for l := s; l != nil; l = l.parent {
		for _, t := range l.byMethod[name] {
			s.methodValueDispatch(mv, t)
		}
	}
	for _, src := range mv.recv {
		if src.obj != nil {
			if src.obj.kind == objType {
				s.methodValueDispatch(mv, src.obj.typ)
			}
			continue
		}
		s.mvRecvs[src.node] = append(s.mvRecvs[src.node], mv)
		for _, o := range s.objects(src.node) {
			if o.kind == objType {
				s.methodValueDispatch(mv, o.typ)
			}
		}
	}
}

// implementation is the method of a dynamic type that a call of an interface's method reaches.
func implementation(t, ifaceType types.Type, m *types.Func) *types.Func {
	iface, ok := ifaceType.Underlying().(*types.Interface)
	if !ok || !types.Implements(t, iface) {
		return nil
	}
	obj, _, _ := types.LookupFieldOrMethod(t, true, m.Pkg(), m.Name())
	f, _ := obj.(*types.Func)
	return f
}

func (s *state) ifaceDispatch(site *callSite, t types.Type) {
	if f := implementation(t, site.iface, site.method); f != nil {
		s.dispatch(site, s.p.funcObj(f))
	}
}

func (s *state) methodValueDispatch(mv methodValue, t types.Type) {
	f := implementation(t, mv.iface, mv.method)
	if f == nil {
		return
	}
	key := mvKey{mv.node, f}
	for l := s; l != nil; l = l.parent {
		if l.mvDispatched[key] {
			return
		}
	}
	s.mvDispatched[key] = true
	s.add(mv.node, s.p.funcObj(f))
	s.bindReceiver(f, mv.recv)
}

// dispatch applies one callee object to a call: a repository body is reached with its parameters
// and receiver bound to the call's, a function outside the repository makes the call's results,
// and a function value made outside the repository or one the walk cannot see makes them too and
// may call each function value the call passes it.
func (s *state) dispatch(site *callSite, o *object) {
	key := siteObject{site, o}
	for l := s; l != nil; l = l.parent {
		if l.dispatched[key] {
			return
		}
	}
	s.dispatched[key] = true
	s.callees[site] = append(s.callees[site], o)
	switch o.kind {
	case objFunc:
		if body := s.p.decls[o.fn]; body != nil {
			s.enter(site, body)
		} else {
			s.outside(site, o.fn)
		}
	case objLit:
		s.enter(site, o.lit)
	case objMade:
		s.callMade(site, o.site)
	case objUnknown:
		unknown := s.p.unknown(site.call.Pos(), "a result of a call that does not resolve")
		for i, r := range site.results {
			s.add(r, unknown)
			s.add(site.resElems[i], unknown)
		}
		s.escapeArgs(site, escapeTo{holder: site.holder, via: site})
	}
}

func (s *state) enter(site *callSite, body *funcNode) {
	s.edge(site.holder, body)
	s.activate(body)
	if body.sig == nil {
		return
	}
	args := site.args
	if site.tuple != nil {
		args = site.tuple
	}
	params := body.sig.Params()
	for i := range params.Len() {
		v := params.At(i)
		if body.sig.Variadic() && i == params.Len()-1 {
			elem := s.p.elemNode(containerElem(v.Type()))
			if elem != nil && !site.call.Ellipsis.IsValid() {
				for j := i; j < len(args); j++ {
					for _, src := range args[j] {
						s.addFlow(src, elem)
					}
				}
			}
			continue
		}
		if i >= len(args) || !s.p.tracked(v.Type()) {
			continue
		}
		pn := s.p.varNode(v)
		for _, src := range args[i] {
			s.addFlow(src, pn)
		}
	}
	if recv := body.sig.Recv(); recv != nil && s.p.tracked(recv.Type()) {
		for _, src := range site.recv {
			s.addFlow(src, s.p.varNode(recv))
		}
	}
	for i, r := range site.results {
		if r != nil && i < len(body.results) && body.results[i] != nil {
			s.addFlow(source{node: body.results[i]}, r)
		}
	}
}

// natsInputs are the NATS values a call takes: its receiver, where the method is one of a NATS
// type, and its arguments of NATS types.
func (s *state) natsInputs(site *callSite) []source {
	var in []source
	if site.natsRecv {
		in = append(in, site.recv...)
	}
	for i, arg := range site.argExprs {
		t := site.holder.pkg.info.TypeOf(arg)
		if isNATS(t) {
			in = append(in, site.args[i]...)
		}
		if e := site.argElems[i]; e != nil && isNATS(e.typ) {
			in = append(in, source{node: e})
		}
	}
	return in
}

// outside applies a call of a function outside the repository: a NATS value it returns belongs to
// the connections its NATS inputs belong to, nats.Connect makes a connection, any other value it
// returns was made outside by this call, and each function value it is given is called by code
// outside.
func (s *state) outside(site *callSite, fn *types.Func) {
	natsCall := fn.Pkg() != nil && isNATSPackage(fn.Pkg().Path())
	in := s.natsInputs(site)
	for i, r := range site.results {
		switch {
		case r == nil:
		case isNATSFunc(fn, "Connect") || (recvTypeName(fn) == "Options" && natsCall && fn.Name() == "Connect"):
			s.add(r, s.p.conn(site))
		case isNATS(r.typ) && !isFunc(r.typ):
			for _, src := range in {
				s.addFlow(src, r)
			}
		default:
			s.add(r, s.p.made(fn, site))
		}
		if e := site.resElems[i]; e != nil {
			if isNATS(e.typ) && !isFunc(e.typ) {
				for _, src := range in {
					s.addFlow(src, e)
				}
			} else {
				s.add(e, s.p.made(fn, site))
			}
		}
	}
	to := escapeTo{holder: site.holder, via: site}
	if natsCall {
		to.call = site
	}
	s.escapeArgs(site, to)
}

// callMade applies a call of a function value made outside the repository by the call maker: its
// results are made outside by this call, each function value it is given is called by code
// outside, and it may call each function value handed to maker.
func (s *state) callMade(site, maker *callSite) {
	made := s.p.made(nil, site)
	for i, r := range site.results {
		s.add(r, made)
		s.add(site.resElems[i], made)
	}
	s.escapeArgs(site, escapeTo{holder: site.holder, via: site})
	if maker == nil {
		return
	}
	s.madeCalls[maker] = append(s.madeCalls[maker], site.holder)
	for l := s; l != nil; l = l.parent {
		for _, body := range l.escapedVia[maker] {
			s.edge(site.holder, body)
		}
	}
}

// escapeArgs hands each function value a call passes, its arguments' elements included, to code
// outside the repository.
func (s *state) escapeArgs(site *callSite, to escapeTo) {
	args := site.args
	if site.tuple != nil {
		args = site.tuple
	}
	for _, arg := range args {
		for _, src := range arg {
			s.addEscape(src, to)
		}
	}
	for _, e := range site.argElems {
		if e != nil {
			s.addEscape(source{node: e}, to)
		}
	}
}

func (s *state) addEscape(src source, to escapeTo) {
	if src.obj != nil {
		s.escape(src.obj, to)
		return
	}
	s.escs[src.node] = append(s.escs[src.node], to)
	for _, o := range s.objects(src.node) {
		s.escape(o, to)
	}
}

// escape makes a repository function that code outside the repository may call reached from the
// body that hands it out, and from each body that calls a function value the code it was handed
// to made. What that code passes its parameters is a value the walk cannot see, unless it is a
// NATS value of the NATS call the function was handed to, which belongs to that call's
// connections. Its receiver was bound where the method value or the conversion was made.
func (s *state) escape(o *object, to escapeTo) {
	var body *funcNode
	switch o.kind {
	case objFunc:
		body = s.p.decls[o.fn]
	case objLit:
		body = o.lit
	}
	if body == nil {
		return
	}
	s.edge(to.holder, body)
	key := escapeKey{body, to.call, to.via}
	for l := s; l != nil; l = l.parent {
		if l.escaped[key] {
			return
		}
	}
	s.escaped[key] = true
	if to.via != nil {
		s.escapedVia[to.via] = append(s.escapedVia[to.via], body)
		for l := s; l != nil; l = l.parent {
			for _, caller := range l.madeCalls[to.via] {
				s.edge(caller, body)
			}
		}
	}
	s.activate(body)
	if body.sig == nil {
		return
	}
	unknown := s.p.unknown(0, "a value code outside the repository passes to %s", body.describe(s.p.fset))
	var in []source
	if to.call != nil {
		in = s.natsInputs(to.call)
	}
	params := body.sig.Params()
	for i := range params.Len() {
		v := params.At(i)
		var target *node
		switch {
		case body.sig.Variadic() && i == params.Len()-1:
			target = s.p.elemNode(containerElem(v.Type()))
		case s.p.tracked(v.Type()):
			target = s.p.varNode(v)
		}
		if target == nil {
			continue
		}
		if in != nil && isNATS(target.typ) && !isFunc(target.typ) {
			for _, src := range in {
				s.addFlow(src, target)
			}
			continue
		}
		s.add(target, unknown)
	}
}

// solve runs the fixpoint until no node gains an object.
func (s *state) solve() {
	for len(s.work) > 0 {
		w := s.work[len(s.work)-1]
		s.work = s.work[:len(s.work)-1]
		for l := s; l != nil; l = l.parent {
			for _, to := range l.copies[w.n] {
				s.add(to, w.o)
			}
			for _, site := range l.sites[w.n] {
				s.dispatch(site, w.o)
			}
			for _, to := range l.escs[w.n] {
				s.escape(w.o, to)
			}
			if w.o.kind == objType {
				for _, site := range l.recvSites[w.n] {
					s.ifaceDispatch(site, w.o.typ)
				}
				for _, mv := range l.mvRecvs[w.n] {
					s.methodValueDispatch(mv, w.o.typ)
				}
			}
		}
	}
}

// binaryBase solves what every test of one test binary starts from. Another test or TestMain can
// leave a value in a package-level variable, so what a package-level variable holds, and what the
// fields, elements and keys of the values it holds hold, comes from every store in every body of
// the repository packages the binary links, and so do the types converted to an interface such a
// variable holds. On that, the base reaches its packages' init functions and variable
// initializers, and its TestMain.
func (p *program) binaryBase(importPath string, deps []string) *state {
	testIDs := []string{importPath + " [" + importPath + ".test]", importPath + "_test [" + importPath + ".test]"}
	linked := map[*typedPkg]bool{}
	for _, id := range append(slices.Clone(testIDs), deps...) {
		if t := p.l.typed[id]; t != nil && t.types != nil {
			linked[t] = true
		}
	}
	var pkgs []*typedPkg
	for t := range linked {
		pkgs = append(pkgs, t)
	}
	slices.SortFunc(pkgs, func(a, b *typedPkg) int { return strings.Compare(a.id, b.id) })
	all := newState(p, nil)
	for _, t := range pkgs {
		for _, body := range p.bodies[t] {
			all.activate(body)
		}
	}
	all.solve()
	base := newState(p, nil)
	held := heldTypes{}
	for v, n := range p.vars {
		if v.IsField() || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() || !linked[p.repo[v.Pkg()]] {
			continue
		}
		for _, o := range all.objects(n) {
			base.add(n, o)
		}
	}
	for _, t := range pkgs {
		scope := t.types.Scope()
		for _, name := range scope.Names() {
			if v, ok := scope.Lookup(name).(*types.Var); ok {
				held.add(v.Type())
			}
		}
	}
	for _, f := range held.fields {
		if n := p.vars[f]; n != nil {
			for _, o := range all.objects(n) {
				base.add(n, o)
			}
		}
	}
	for _, t := range held.elems {
		if n := p.elems[types.TypeString(t, nil)]; n != nil {
			for _, o := range all.objects(n) {
				base.add(n, o)
			}
		}
	}
	for _, fn := range all.order {
		for _, c := range p.template(fn).convs {
			if held.holdsInterface(c.iface) && !p.repoInterface(c.iface) {
				base.addRuntimeType(c.typ)
			}
		}
	}
	for _, t := range pkgs {
		for _, root := range p.roots[t] {
			base.activate(root)
		}
		if slices.Contains(testIDs, t.id) {
			if fn, ok := t.types.Scope().Lookup("TestMain").(*types.Func); ok && p.decls[fn] != nil {
				base.activate(p.decls[fn])
			}
		}
	}
	base.solve()
	return base
}

// heldTypes are the types a package-level variable holds, through pointers, struct fields and the
// elements and keys of slices, arrays, maps and channels: each struct field, each element or key
// type and each interface with methods met on the way.
type heldTypes struct {
	seen   map[string][]types.Type
	fields []*types.Var
	elems  []types.Type
	ifaces map[string][]types.Type
}

func (h *heldTypes) add(t types.Type) {
	if t == nil || !h.first(t) {
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		if _, param := types.Unalias(t).(*types.TypeParam); !param && u.NumMethods() > 0 {
			if h.ifaces == nil {
				h.ifaces = map[string][]types.Type{}
			}
			key := types.TypeString(t, nil)
			h.ifaces[key] = append(h.ifaces[key], t)
		}
	case *types.Pointer:
		h.add(u.Elem())
	case *types.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			h.fields = append(h.fields, f.Origin())
			h.add(f.Type())
		}
	case *types.Slice:
		h.addElem(u.Elem())
	case *types.Array:
		h.addElem(u.Elem())
	case *types.Map:
		h.addElem(u.Key())
		h.addElem(u.Elem())
	case *types.Chan:
		h.addElem(u.Elem())
	}
}

// first reports whether the type is met for the first time, and marks it met.
func (h *heldTypes) first(t types.Type) bool {
	if h.seen == nil {
		h.seen = map[string][]types.Type{}
	}
	key := types.TypeString(t, nil)
	if slices.ContainsFunc(h.seen[key], func(have types.Type) bool { return types.Identical(have, t) }) {
		return false
	}
	h.seen[key] = append(h.seen[key], t)
	return true
}

func (h *heldTypes) addElem(t types.Type) {
	if !slices.ContainsFunc(h.elems, func(have types.Type) bool { return types.Identical(have, t) }) {
		h.elems = append(h.elems, t)
	}
	h.add(t)
}

func (h *heldTypes) holdsInterface(t types.Type) bool {
	return slices.ContainsFunc(h.ifaces[types.TypeString(t, nil)], func(have types.Type) bool { return types.Identical(have, t) })
}
