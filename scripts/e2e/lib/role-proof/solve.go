//go:build ignore

package main

import (
	"fmt"
	"go/types"
	"slices"
)

// state is one fixpoint over calls, stores and conversions together: what each node can hold,
// the bodies reached, the call graph, and the types converted to an interface. A per-test state
// layers over its test binary's seed, which it reads and never writes, so the seed is built once
// for every test of the binary. A state that walks candidates, the seed and each per-test state,
// also takes as callees of a call through a function value the walk cannot see or that reaches
// no callee, and as what a bubble whose callback the walk cannot see runs, the candidates of its
// signature: each function, method value and function literal of that signature that its reach
// uses as a value. bin is the test binary whose facts, of the packages it links, the state reads.
type state struct {
	p          *program
	bin        *binary
	parent     *state
	candidates bool

	pts          map[*node]map[*object]bool
	reach        map[*funcNode]bool
	order        []*funcNode
	edges        map[*funcNode]map[*funcNode]bool
	copies       map[*node][]*node
	sockFlows    map[*node][]*node
	sites        map[*node][]*callSite
	recvSites    map[*node][]*callSite
	escs         map[*node][]escapeTo
	mvRecvs      map[*node][]methodValue
	ifaceSites   map[string][]*callSite
	mvals        map[string][]methodValue
	rtypes       map[types.Type]bool
	byMethod     map[string][]types.Type
	dispatched   map[siteObject]bool
	mvDispatched map[mvKey]bool
	callees      map[*callSite][]*object
	escaped      map[escapeKey]bool
	escapedVia   map[*callSite][]*funcNode
	madeCalls    map[*callSite][]*funcNode
	promoted     map[*node][]promotedUse
	promotedSeen map[promotedUse]bool
	startsMemo   map[*funcNode]bool
	usesSeen     map[*funcNode]bool
	valueUses    map[types.Type][]*funcNode
	valueSites   map[types.Type][]candidateSite
	callbacks    map[*callSite][]*funcNode
	filed        map[*callSite]bool
	calleeless   map[*callSite]bool
	work         []pending
}

// candidateSite is a call through a function value the walk cannot see or that reaches no callee,
// or a bubble start whose callback it cannot see, with the signature its candidates have.
type candidateSite struct {
	site     *callSite
	sig      *types.Signature
	callback bool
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

func newState(b *binary, parent *state) *state {
	return &state{
		p:            b.p,
		bin:          b,
		parent:       parent,
		pts:          map[*node]map[*object]bool{},
		reach:        map[*funcNode]bool{},
		edges:        map[*funcNode]map[*funcNode]bool{},
		copies:       map[*node][]*node{},
		sockFlows:    map[*node][]*node{},
		sites:        map[*node][]*callSite{},
		recvSites:    map[*node][]*callSite{},
		escs:         map[*node][]escapeTo{},
		mvRecvs:      map[*node][]methodValue{},
		ifaceSites:   map[string][]*callSite{},
		mvals:        map[string][]methodValue{},
		rtypes:       map[types.Type]bool{},
		byMethod:     map[string][]types.Type{},
		dispatched:   map[siteObject]bool{},
		mvDispatched: map[mvKey]bool{},
		callees:      map[*callSite][]*object{},
		escaped:      map[escapeKey]bool{},
		escapedVia:   map[*callSite][]*funcNode{},
		madeCalls:    map[*callSite][]*funcNode{},
		promoted:     map[*node][]promotedUse{},
		promotedSeen: map[promotedUse]bool{},
		startsMemo:   map[*funcNode]bool{},
		usesSeen:     map[*funcNode]bool{},
		valueUses:    map[types.Type][]*funcNode{},
		valueSites:   map[types.Type][]candidateSite{},
		callbacks:    map[*callSite][]*funcNode{},
		filed:        map[*callSite]bool{},
		calleeless:   map[*callSite]bool{},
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
	if n == nil || (n.socketOnly && !o.socketLike()) || s.has(n, o) {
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
	if to.socketOnly {
		s.addSockFlow(from, to)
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

// addSockFlow makes to hold each socket value and each NATS connection from holds.
func (s *state) addSockFlow(from source, to *node) {
	if to == nil {
		return
	}
	if from.obj != nil {
		if from.obj.socketLike() {
			s.add(to, from.obj)
		}
		return
	}
	s.sockFlows[from.node] = append(s.sockFlows[from.node], to)
	for _, o := range s.objects(from.node) {
		if o.socketLike() {
			s.add(to, o)
		}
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
	for _, f := range t.sockFlows {
		s.addSockFlow(f.from, f.to)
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
	for _, r := range t.unseen {
		if r.v != nil && !s.bin.taken.vars[r.v] {
			s.addFlow(source{node: r.vn}, r.node)
			continue
		}
		s.add(r.node, r.unknown)
		s.addUnseenSocket(r.node, r.unknown)
	}
	if s.candidates {
		for _, use := range t.uses {
			s.addValueUse(use)
		}
	}
}

// addValueUse files a function, method or literal the reach uses as a value as a candidate of
// its signature, by the signature's identity, and walks it for each candidate site of that
// signature.
func (s *state) addValueUse(use *funcNode) {
	if use.sig == nil {
		return
	}
	for l := s; l != nil; l = l.parent {
		if l.usesSeen[use] {
			return
		}
	}
	s.usesSeen[use] = true
	key := s.p.intern(use.sig)
	s.valueUses[key] = append(s.valueUses[key], use)
	for l := s; l != nil; l = l.parent {
		for _, cs := range l.valueSites[key] {
			s.candidate(cs, use)
		}
	}
}

// addValueSite files a candidate site, and walks each candidate of its signature for it.
func (s *state) addValueSite(cs candidateSite) {
	key := s.p.intern(cs.sig)
	s.valueSites[key] = append(s.valueSites[key], cs)
	for l := s; l != nil; l = l.parent {
		for _, use := range l.valueUses[key] {
			s.candidate(cs, use)
		}
	}
}

// candidate walks one candidate for a candidate site of its signature: as a callee of the call,
// or as what code outside the repository may call from the bubble's start, with what code outside
// passes it.
func (s *state) candidate(cs candidateSite, use *funcNode) {
	o := s.p.nodeObj(use)
	if o == nil {
		return
	}
	if !cs.callback {
		s.dispatch(cs.site, o)
		return
	}
	s.callbacks[cs.site] = append(s.callbacks[cs.site], use)
	s.escape(o, escapeTo{holder: cs.site.holder})
}

// callbackCandidates are the candidates a bubble start whose callback the walk cannot see runs.
func (s *state) callbackCandidates(site *callSite) []*funcNode {
	var out []*funcNode
	for l := s; l != nil; l = l.parent {
		out = append(out, l.callbacks[site]...)
	}
	return out
}

// settle solves the state and, in a state that walks candidates, files as a candidate site each
// bubble start whose callback the walk cannot see and each call through a function value that
// reaches no callee, and solves again, until no such call is left to file. A call through an
// interface's method already reaches that method of each runtime type of the reach that
// implements the interface, its candidates, so it is filed for none.
func (s *state) settle() {
	s.solve()
	if !s.candidates {
		return
	}
	for {
		filed := false
		for _, fn := range s.reachable() {
			for _, site := range s.p.template(fn).calls {
				if s.isFiled(site) {
					continue
				}
				cs := candidateSite{site: site, sig: s.unseenCallback(site), callback: true}
				if cs.sig == nil && site.iface == nil && len(s.siteCallees(site)) == 0 {
					cs = candidateSite{site: site, sig: calleeSig(site)}
					s.calleeless[site] = true
				}
				if cs.sig != nil {
					s.filed[site] = true
					s.addValueSite(cs)
					filed = true
				}
			}
		}
		if !filed {
			return
		}
		s.solve()
	}
}

// isFiled reports whether a layer has filed a call as a candidate site.
func (s *state) isFiled(site *callSite) bool {
	for l := s; l != nil; l = l.parent {
		if l.filed[site] {
			return true
		}
	}
	return false
}

// reachesNoCallee reports whether a call reaches no callee: none at all, or none but the
// candidates a layer took for it when it reached none.
func (s *state) reachesNoCallee(site *callSite) bool {
	for l := s; l != nil; l = l.parent {
		if l.calleeless[site] {
			return true
		}
	}
	return len(s.siteCallees(site)) == 0
}

// unseenCallback is the signature of the callback of a call that starts a bubble, where the walk
// cannot see that callback, and nil otherwise.
func (s *state) unseenCallback(site *callSite) *types.Signature {
	index := -1
	for _, o := range s.siteCallees(site) {
		if o.kind == objFunc && isSynctestStart(o.fn) {
			index = 0
			if o.fn.Name() == "Test" {
				index = 1
			}
		}
	}
	if index < 0 || index >= len(site.args) {
		return nil
	}
	objs := s.sourceObjects(site.args[index])
	unseen := len(objs) == 0
	for _, o := range objs {
		unseen = unseen || o.kind == objUnknown || o.kind == objMade
	}
	if !unseen {
		return nil
	}
	t := site.paramType(index)
	if t == nil {
		return nil
	}
	sig, _ := t.Underlying().(*types.Signature)
	return sig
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

// hasRuntimeType reports whether a layer has made a type, by its identity, one that interface
// calls dispatch to.
func (s *state) hasRuntimeType(t types.Type) bool {
	for l := s; l != nil; l = l.parent {
		if l.rtypes[t] {
			return true
		}
	}
	return false
}

// addRuntimeType makes a type one that interface calls and method values dispatch to: those of
// the name of each method in its method set.
func (s *state) addRuntimeType(t types.Type) {
	t = s.p.intern(t)
	if s.hasRuntimeType(t) {
		return
	}
	s.rtypes[t] = true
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
		f, field := s.p.methodOf(c.typ, iface.Method(i))
		switch {
		case field != nil:
			s.promote(promotedUse{field: field, method: f, holder: holder})
		case f != nil:
			s.bindReceiver(f, c.value)
			s.escape(s.p.funcObj(f), escapeTo{holder: holder})
		}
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

// implementation is the method of a dynamic type that a call of an interface's method reaches,
// and the embedded field it goes on through where methodOf names one.
func (p *program) implementation(t, ifaceType types.Type, m *types.Func) (*types.Func, *types.Var) {
	iface, ok := ifaceType.Underlying().(*types.Interface)
	if !ok || !types.Implements(t, iface) {
		return nil, nil
	}
	return p.methodOf(t, m)
}

func (s *state) ifaceDispatch(site *callSite, t types.Type) {
	switch f, field := s.p.implementation(t, site.iface, site.method); {
	case field != nil:
		s.promote(promotedUse{field: field, method: f, site: site})
	case f != nil:
		s.dispatch(site, s.p.funcObj(f))
	}
}

func (s *state) methodValueDispatch(mv methodValue, t types.Type) {
	f, field := s.p.implementation(t, mv.iface, mv.method)
	switch {
	case field != nil:
		s.promote(promotedUse{field: field, method: f, mv: mv.node})
		return
	case f == nil:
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

// promotedUse is a use of a method a type promotes from an embedded field of a repository
// interface: a call through it, a method value of it, or a conversion that hands it to code
// outside the repository (holder). Each is a use of that method of each value the field's
// location holds.
type promotedUse struct {
	field  *types.Var
	method *types.Func
	site   *callSite
	mv     *node
	holder *funcNode
}

// promote applies a use of a promoted method to each value the embedded field's location holds,
// and to each it gains. A field whose address a package the binary links takes holds a value the
// walk cannot see, one for each field, lost at that field's places.
func (s *state) promote(u promotedUse) {
	for l := s; l != nil; l = l.parent {
		if l.promotedSeen[u] {
			return
		}
	}
	s.promotedSeen[u] = true
	if s.bin.taken.vars[u.field] {
		s.applyPromoted(u, s.p.unknown(0, varPlace(u.field), "the embedded field %s, whose address is taken", u.field.Name()))
		return
	}
	n := s.p.varNode(u.field)
	s.promoted[n] = append(s.promoted[n], u)
	for _, o := range s.objects(n) {
		s.applyPromoted(u, o)
	}
}

// applyPromoted applies a use of a promoted method to one value of the embedded field: the method
// of its dynamic type, through that type's own embedded field where it promotes the method too.
// A value whose dynamic type the walk cannot see is the callee, so the call does not resolve, and
// a socket value is the callee, so the call is classified as taking it.
func (s *state) applyPromoted(u promotedUse, o *object) {
	callee := o
	switch o.kind {
	case objType:
		f, inner := s.p.methodOf(o.typ, u.method)
		switch {
		case inner != nil:
			s.promote(promotedUse{field: inner, method: f, site: u.site, mv: u.mv, holder: u.holder})
			return
		case f == nil:
			return
		}
		s.bindReceiver(f, []source{{node: s.p.varNode(u.field)}})
		callee = s.p.funcObj(f)
		if u.site == nil && u.mv == nil {
			s.escape(callee, escapeTo{holder: u.holder})
			return
		}
	case objMade:
		callee = s.p.obj(objKey{kind: objUnknown, v: u.field, why: fmt.Sprintf("the embedded field %s, which holds an interface value code outside the repository made, whose dynamic type the walk cannot see", u.field.Name())})
	case objUnknown, objSocket, objConn:
	default:
		return
	}
	switch {
	case u.site != nil:
		s.dispatch(u.site, callee)
	case u.mv != nil:
		s.add(u.mv, callee)
	}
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
		unknown := s.p.unknown(site.call.Pos(), place{}, "a result of a call that does not resolve")
		for i, r := range site.results {
			for _, n := range []*node{r, site.resElems[i]} {
				s.add(n, unknown)
				s.addUnseenSocket(n, unknown)
				s.socketResult(site, n, "")
			}
		}
		s.escapeArgs(site, escapeTo{holder: site.holder, via: site})
		if s.candidates && site.iface == nil {
			if sig := calleeSig(site); sig != nil {
				s.addValueSite(candidateSite{site: site, sig: sig})
			}
		}
	}
}

func (s *state) enter(site *callSite, body *funcNode) {
	s.edge(site.holder, body)
	s.activate(body)
	if body.sig == nil {
		return
	}
	args := site.args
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
	for i, t := range site.argTypes {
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
// returns was made outside by this call, with the socket values socketResult gives it, and each
// function value it is given is called by code outside.
func (s *state) outside(site *callSite, fn *types.Func) {
	natsCall := fn.Pkg() != nil && isNATSPackage(fn.Pkg().Path())
	in := s.natsInputs(site)
	op := socketOp(fn)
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
			s.socketResult(site, r, op)
		}
		if e := site.resElems[i]; e != nil {
			if isNATS(e.typ) && !isFunc(e.typ) {
				for _, src := range in {
					s.addFlow(src, e)
				}
			} else {
				s.add(e, s.p.made(fn, site))
				s.socketResult(site, e, op)
			}
		}
	}
	to := escapeTo{holder: site.holder, via: site}
	if natsCall {
		to.call = site
	}
	s.escapeArgs(site, to)
}

// socketResult gives a result of a call of code outside the repository the socket values it is,
// where its type can carry one: the result of a socket operation (op names it) is one, and so is
// the result of a call that takes one as its receiver or an argument.
func (s *state) socketResult(site *callSite, r *node, op string) {
	if r == nil || !r.socketOnly {
		return
	}
	if op != "" {
		at := s.p.fset.Position(site.call.Pos())
		s.add(r, s.p.socket(fmt.Sprintf("the result of %s at %s:%d", op, at.Filename, at.Line)))
	}
	for _, src := range site.recv {
		s.addSockFlow(src, r)
	}
	for _, arg := range site.args {
		for _, src := range arg {
			s.addSockFlow(src, r)
		}
	}
	for _, e := range site.argElems {
		if e != nil {
			s.addSockFlow(source{node: e}, r)
		}
	}
}

// addUnseenSocket gives a location that receives a value the walk cannot see the socket value
// that value is, where a socket type the binary links implements the location's type.
func (s *state) addUnseenSocket(n *node, unknown *object) {
	if n != nil && s.bin.couldHoldSocket(n.typ) {
		s.add(n, s.p.socket("a value the walk cannot see: "+unknown.why))
	}
}

// callMade applies a call of a function value made outside the repository by the call maker: its
// results are made outside by this call, with the socket values socketResult gives them, each
// function value it is given is called by code outside, and it may call each function value
// handed to maker.
func (s *state) callMade(site, maker *callSite) {
	made := s.p.made(nil, site)
	for i, r := range site.results {
		for _, n := range []*node{r, site.resElems[i]} {
			s.add(n, made)
			s.socketResult(site, n, "")
		}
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
	for _, arg := range site.args {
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
// to made. What that code passes its parameters is a value the walk cannot see, and a socket value
// where a parameter's type could hold one, unless it is a NATS value of the NATS call the
// function was handed to, which belongs to that call's connections. Its receiver was bound where
// the method value or the conversion was made.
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
	unknown := s.p.obj(objKey{kind: objUnknown, body: body, why: fmt.Sprintf("a value code outside the repository passes to %s", body.name(s.p.fset))})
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
		s.addUnseenSocket(target, unknown)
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
			if w.o.socketLike() {
				for _, to := range l.sockFlows[w.n] {
					s.add(to, w.o)
				}
			}
			for _, site := range l.sites[w.n] {
				s.dispatch(site, w.o)
			}
			for _, to := range l.escs[w.n] {
				s.escape(w.o, to)
			}
			for _, u := range l.promoted[w.n] {
				s.applyPromoted(u, w.o)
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

// heldTypes are the types a package-level variable holds, through pointers, struct fields and the
// elements and keys of slices, arrays, maps and channels: each struct field, each element or key
// type and each interface with methods met on the way, each type by its identity, interned by p.
type heldTypes struct {
	p      *program
	seen   map[types.Type]bool
	fields []*types.Var
	elems  []types.Type
	ifaces map[types.Type]bool
}

func (h *heldTypes) add(t types.Type) {
	if t == nil || !h.first(t) {
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		if _, param := types.Unalias(t).(*types.TypeParam); !param && u.NumMethods() > 0 {
			if h.ifaces == nil {
				h.ifaces = map[types.Type]bool{}
			}
			h.ifaces[h.p.intern(t)] = true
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
		h.seen = map[types.Type]bool{}
	}
	t = h.p.intern(t)
	if h.seen[t] {
		return false
	}
	h.seen[t] = true
	return true
}

func (h *heldTypes) addElem(t types.Type) {
	if c := h.p.intern(t); !slices.Contains(h.elems, c) {
		h.elems = append(h.elems, c)
	}
	h.add(t)
}

func (h *heldTypes) holdsInterface(t types.Type) bool { return h.ifaces[h.p.intern(t)] }

// placesOf names the places a variable, field or element node is: the variable, field or element,
// and, where a package the binary links takes its address, a pointer's target of its type.
func (s *state) placesOf(n *node) []place {
	switch {
	case n.v != nil && s.bin.taken.vars[n.v]:
		return s.p.lostPlaces(varPlace(n.v))
	case n.v != nil:
		return []place{varPlace(n.v)}
	case n.elem && s.bin.taken.elems[n.typ]:
		return s.p.lostPlaces(place{kind: placeElement, t: n.typ})
	case n.elem:
		return []place{{kind: placeElement, t: n.typ}}
	}
	return nil
}
