//go:build ignore

package main

import (
	"go/ast"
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

	pts        map[*node]map[*object]bool
	reach      map[*funcNode]bool
	order      []*funcNode
	edges      map[*funcNode]map[*funcNode]bool
	copies     map[*node][]*node
	sites      map[*node][]*callSite
	escs       map[*node][]escapeTo
	ifaceSites []*callSite
	mvals      []methodValue
	rtypes     map[string][]types.Type
	rorder     []types.Type
	dispatched map[siteObject]bool
	callees    map[*callSite][]*object
	escaped    map[escapeKey]bool
	work       []pending
}

type pending struct {
	n *node
	o *object
}

type siteObject struct {
	site *callSite
	o    *object
}

// escapeTo is where a value leaves the repository: the body that hands it to code outside, and
// the call it hands it through.
type escapeTo struct {
	holder *funcNode
	call   *callSite
}

type escapeKey struct {
	fn   *funcNode
	call *callSite
}

func newState(p *program, parent *state) *state {
	return &state{
		p:          p,
		parent:     parent,
		pts:        map[*node]map[*object]bool{},
		reach:      map[*funcNode]bool{},
		edges:      map[*funcNode]map[*funcNode]bool{},
		copies:     map[*node][]*node{},
		sites:      map[*node][]*callSite{},
		escs:       map[*node][]escapeTo{},
		rtypes:     map[string][]types.Type{},
		dispatched: map[siteObject]bool{},
		callees:    map[*callSite][]*object{},
		escaped:    map[escapeKey]bool{},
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
	for l := s.parent; l != nil; l = l.parent {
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

func (s *state) addSite(site *callSite) {
	if site.iface != nil {
		s.ifaceSites = append(s.ifaceSites, site)
		for _, t := range s.runtimeTypes() {
			s.ifaceDispatch(site, t)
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

func (s *state) runtimeTypes() []types.Type {
	if s.parent == nil {
		return s.rorder
	}
	return append(append([]types.Type{}, s.parent.runtimeTypes()...), s.rorder...)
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

// addConversion makes a type converted to an interface a type interface calls dispatch to. Code
// outside the repository may call, on a value of an interface it declares, each method that
// interface names.
func (s *state) addConversion(c conversion, holder *funcNode) {
	if !s.hasRuntimeType(c.typ) {
		key := types.TypeString(c.typ, nil)
		s.rtypes[key] = append(s.rtypes[key], c.typ)
		s.rorder = append(s.rorder, c.typ)
		for l := s; l != nil; l = l.parent {
			for _, site := range l.ifaceSites {
				s.ifaceDispatch(site, c.typ)
			}
			for _, mv := range l.mvals {
				s.methodValueDispatch(mv, c.typ)
			}
		}
	}
	if s.p.repoInterface(c.iface) {
		return
	}
	iface := c.iface.Underlying().(*types.Interface)
	for i := range iface.NumMethods() {
		m := iface.Method(i)
		obj, _, _ := types.LookupFieldOrMethod(c.typ, true, m.Pkg(), m.Name())
		if f, ok := obj.(*types.Func); ok {
			s.escape(s.p.funcObj(f), escapeTo{holder: holder})
		}
	}
}

func (s *state) addMethodValue(mv methodValue) {
	s.mvals = append(s.mvals, mv)
	for _, t := range s.runtimeTypes() {
		s.methodValueDispatch(mv, t)
	}
}

// implementation is the method of a runtime type that a call of an interface's method reaches.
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
	if f := implementation(t, mv.iface, mv.method); f != nil {
		s.add(mv.node, s.p.funcObj(f))
	}
}

// dispatch applies one callee object to a call: a repository body is reached with its parameters
// bound to the call's arguments, and a function outside the repository makes the call's results.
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
			s.enter(site, body, site.iface == nil)
		} else {
			s.outside(site, o.fn)
		}
	case objLit:
		s.enter(site, o.lit, false)
	case objMade:
		for _, r := range site.results {
			s.add(r, s.p.made(nil))
		}
	case objUnknown:
		for _, r := range site.results {
			s.add(r, s.p.unknown(site.call.Pos(), "a result of a call that does not resolve"))
		}
	}
}

func (s *state) enter(site *callSite, body *funcNode, bindRecv bool) {
	s.edge(site.holder, body)
	s.activate(body)
	if body.sig == nil {
		return
	}
	params := body.sig.Params()
	for i := range params.Len() {
		v := params.At(i)
		if body.sig.Variadic() && i == params.Len()-1 {
			elem := s.p.elemNode(containerElem(v.Type()))
			if elem != nil && !site.call.Ellipsis.IsValid() {
				for j := i; j < len(site.args); j++ {
					for _, src := range site.args[j] {
						s.addFlow(src, elem)
					}
				}
			}
			continue
		}
		if !s.p.tracked(v.Type()) {
			continue
		}
		pn := s.p.varNode(v)
		if len(site.argExprs) == 1 && params.Len() > 1 {
			if inner := s.p.sites[unparenCall(site.argExprs[0])]; inner != nil && i < len(inner.results) {
				s.addFlow(source{node: inner.results[i]}, pn)
			}
			continue
		}
		if i < len(site.args) {
			for _, src := range site.args[i] {
				s.addFlow(src, pn)
			}
		}
	}
	if recv := body.sig.Recv(); bindRecv && recv != nil && s.p.tracked(recv.Type()) {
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

func unparenCall(e ast.Expr) *ast.CallExpr {
	call, _ := ast.Unparen(e).(*ast.CallExpr)
	return call
}

// natsInputs are the NATS values a call takes: its receiver and its arguments of NATS types.
func (s *state) natsInputs(site *callSite) []source {
	var in []source
	if site.recvExpr != nil && isNATS(site.holder.pkg.info.TypeOf(site.recvExpr)) {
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
// returns was made outside, and each function value it is given is called by code outside.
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
			s.add(r, s.p.made(fn))
		}
		if e := site.resElems[i]; e != nil {
			if isNATS(e.typ) && !isFunc(e.typ) {
				for _, src := range in {
					s.addFlow(src, e)
				}
			} else {
				s.add(e, s.p.made(fn))
			}
		}
	}
	to := escapeTo{holder: site.holder}
	if natsCall {
		to.call = site
	}
	for i := range site.argExprs {
		for _, src := range site.args[i] {
			s.addEscape(src, to)
		}
		if e := site.argElems[i]; e != nil {
			s.addEscape(source{node: e}, to)
		}
	}
}

func isNATSPackage(path string) bool {
	return path == natsPath || strings.HasPrefix(path, natsPath+"/")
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
// body that hands it out. What that code passes it is a value the walk cannot see, unless it is a
// NATS value of the NATS call the function was handed to, which belongs to that call's
// connections.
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
	key := escapeKey{body, to.call}
	for l := s; l != nil; l = l.parent {
		if l.escaped[key] {
			return
		}
	}
	s.escaped[key] = true
	s.activate(body)
	if body.sig == nil {
		return
	}
	unknown := s.p.unknown(0, "a value code outside the repository passes to %s", body.describe(s.p.fset))
	var in []source
	if to.call != nil {
		in = s.natsInputs(to.call)
	}
	vars := []*types.Var{body.sig.Recv()}
	for i := range body.sig.Params().Len() {
		vars = append(vars, body.sig.Params().At(i))
	}
	for i, v := range vars {
		if v == nil {
			continue
		}
		target := s.p.varNode(v)
		if i > 0 && body.sig.Variadic() && i == len(vars)-1 {
			target = s.p.elemNode(containerElem(v.Type()))
		} else if !s.p.tracked(v.Type()) {
			continue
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
		}
	}
}

// binaryBase solves what every test of one test binary starts from: the stores into
// package-level variables anywhere in the repository code the binary links, since another test or
// TestMain can leave a hook set, and what its packages' init functions and variable initializers
// and its TestMain reach.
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
	for v, n := range p.vars {
		if v.IsField() || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() || !linked[p.repo[v.Pkg()]] {
			continue
		}
		for _, o := range all.objects(n) {
			base.add(n, o)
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
