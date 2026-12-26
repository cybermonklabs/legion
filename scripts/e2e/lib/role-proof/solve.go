//go:build ignore

package main

import (
	"fmt"
	"go/types"
	"slices"
)

type state struct {
	p          *program
	bin        *binary
	parent     *state
	candidates bool

	pts          map[*node]map[*object]bool
	held         map[*node][]*object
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
	handed       map[*funcNode][]handedFunc
	madeCalls    map[*callSite][]*funcNode
	promoted     map[*node][]promotedUse
	promotedSeen map[promotedUse]bool
	startsMemo   map[*funcNode]bool
	usesSeen     map[valueUse]bool
	valueUses    map[types.Type][]valueUse
	valueSites   map[types.Type][]candidateSite
	callbacks    map[*callSite][]source
	filed        map[filing]bool
	calleeless   map[*callSite]bool
	emptied      map[*callSite]bool
	work         []pending
	track        *consulted
}

type consulted struct {
	nodes   map[*node]bool
	sites   map[*callSite]bool
	holders map[*funcNode]bool
}

func newConsulted() *consulted {
	return &consulted{nodes: map[*node]bool{}, sites: map[*callSite]bool{}, holders: map[*funcNode]bool{}}
}

func (c *consulted) node(n *node) {
	if c != nil {
		c.nodes[n] = true
	}
}

func (c *consulted) site(site *callSite) {
	if c != nil {
		c.sites[site] = true
	}
}

func (c *consulted) holder(holder *funcNode) {
	if c != nil {
		c.holders[holder] = true
	}
}

func (c *consulted) addedIn(l *state) bool {
	for n := range c.nodes {
		if len(l.held[n]) > 0 {
			return true
		}
	}
	for site := range c.sites {
		if len(l.callees[site]) > 0 || l.calleeless[site] {
			return true
		}
	}
	for holder := range c.holders {
		if len(l.handed[holder]) > 0 {
			return true
		}
	}
	return false
}

type handedFunc struct {
	via *callSite
	fn  *types.Func
}

func (s *state) hand(holder *funcNode, h handedFunc) {
	for l := s; l != nil; l = l.parent {
		if slices.Contains(l.handed[holder], h) {
			return
		}
	}
	s.handed[holder] = append(s.handed[holder], h)
}

func (s *state) handedBy(holder *funcNode) []handedFunc {
	s.track.holder(holder)
	var out []handedFunc
	for l := s; l != nil; l = l.parent {
		out = append(out, l.handed[holder]...)
	}
	return out
}

type candidateSite struct {
	site     *callSite
	sig      *types.Signature
	callback bool
}

type filing struct {
	site     *callSite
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
	n    *node
	f    *types.Func
	recv *types.Var
}

type escapeTo struct {
	holder *funcNode
	call   *callSite
	via    *callSite
}

type escapeKey struct {
	fn        *funcNode
	call, via *callSite
	recv      *node
}

func (s *state) boundValue(bound *node) source {
	if bound.v != nil && s.bin.taken.vars[bound.v] {
		return source{obj: s.p.unknown(0, varPlace(bound.v), "the embedded field %s, whose address is taken", bound.v.Name())}
	}
	return source{node: bound}
}

func newState(b *binary, parent *state) *state {
	s := &state{
		p:            b.p,
		bin:          b,
		parent:       parent,
		pts:          map[*node]map[*object]bool{},
		held:         map[*node][]*object{},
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
		handed:       map[*funcNode][]handedFunc{},
		madeCalls:    map[*callSite][]*funcNode{},
		promoted:     map[*node][]promotedUse{},
		promotedSeen: map[promotedUse]bool{},
		startsMemo:   map[*funcNode]bool{},
		usesSeen:     map[valueUse]bool{},
		valueUses:    map[types.Type][]valueUse{},
		valueSites:   map[types.Type][]candidateSite{},
		callbacks:    map[*callSite][]source{},
		filed:        map[filing]bool{},
		calleeless:   map[*callSite]bool{},
		emptied:      map[*callSite]bool{},
	}
	if parent == nil {
		s.takenElements()
	}
	return s
}

func (s *state) takenElements() {
	var nodes []*node
	for elem := range s.bin.taken.elems {
		if n := s.p.elemNodeOf(elem); n != nil {
			nodes = append(nodes, n)
		}
	}
	slices.SortFunc(nodes, func(x, y *node) int { return x.id - y.id })
	for _, n := range nodes {
		unknown := s.p.unknown(0, s.p.elemPlace(n.typ), "an element whose address is taken")
		s.add(n, unknown)
		s.addUnseenSocket(n, unknown)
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

func (s *state) objects(n *node) []*object {
	s.track.node(n)
	own := slices.Clip(s.held[n])
	if s.parent == nil {
		return own
	}
	inherited := s.parent.objects(n)
	switch {
	case len(own) == 0:
		return inherited
	case len(inherited) == 0:
		return own
	}
	return append(slices.Clip(inherited), own...)
}

func (s *state) sourceObjects(srcs []source) []*object {
	if len(srcs) == 1 && srcs[0].obj == nil {
		return s.objects(srcs[0].node)
	}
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
	s.held[n] = append(s.held[n], o)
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
	slices.SortFunc(out, func(x, y *funcNode) int { return x.id - y.id })
	return out
}

func (s *state) siteCallees(site *callSite) []*object {
	s.track.site(site)
	own := slices.Clip(s.callees[site])
	if s.parent == nil {
		return own
	}
	inherited := s.parent.siteCallees(site)
	switch {
	case len(inherited) == 0:
		return own
	case len(own) == 0:
		return inherited
	}
	return append(own, inherited...)
}

func (s *state) activate(fn *funcNode) {
	if s.reached(fn) {
		return
	}
	if !s.bin.linked[fn.pkg] {
		defect("a fixpoint of %s entered %s, of %s, which the binary does not link", s.bin.id, fn.name(s.p.fset), fn.pkg.id)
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

func (s *state) addValueUse(use valueUse) {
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

func (s *state) addValueSite(cs candidateSite) {
	key := s.p.intern(cs.sig)
	s.valueSites[key] = append(s.valueSites[key], cs)
	for l := s; l != nil; l = l.parent {
		for _, use := range l.valueUses[key] {
			s.candidate(cs, use)
		}
	}
}

func (s *state) candidate(cs candidateSite, use valueUse) {
	if !cs.callback {
		s.addCallee(cs.site, use.src)
		return
	}
	s.callbacks[cs.site] = append(s.callbacks[cs.site], use.src)
	s.addEscape(use.src, escapeTo{holder: cs.site.holder, via: cs.site})
}

func (s *state) callbackCandidates(site *callSite) []source {
	var out []source
	for l := s; l != nil; l = l.parent {
		out = append(out, l.callbacks[site]...)
	}
	return out
}

func (s *state) useBodies(use valueUse) []*funcNode {
	var out []*funcNode
	for _, o := range s.sourceObjects([]source{use.src}) {
		if body := s.p.bodyOf(o); body != nil {
			out = append(out, body)
		}
	}
	return out
}

func callable(o *object) bool {
	switch o.kind {
	case objFunc, objLit, objMade, objUnknown:
		return true
	}
	return false
}

func dispatchable(o *object) bool {
	switch o.kind {
	case objType, objMade, objUnknown:
		return true
	}
	return false
}

func (s *state) settle() {
	for {
		s.solve()
		var empty []*callSite
		var files []candidateSite
		var noCallee []bool
		var unbound []pending
		for _, fn := range s.reachable() {
			t := s.p.template(fn)
			for _, site := range t.calls {
				calleeless := s.noCallable(site)
				if (calleeless || s.recvUnseen(site)) && !s.isEmptied(site) {
					empty = append(empty, site)
				}
				if !s.candidates {
					continue
				}
				if sig := s.unseenCallback(site); sig != nil && !s.isFiled(filing{site, true}) {
					files = append(files, candidateSite{site: site, sig: sig, callback: true})
					noCallee = append(noCallee, calleeless)
				}
				unseen := slices.ContainsFunc(s.siteCallees(site), func(o *object) bool { return o.kind == objUnknown })
				if site.iface == nil && (calleeless || unseen) && !s.isFiled(filing{site, false}) {
					if sig := calleeSig(site); sig != nil {
						files = append(files, candidateSite{site: site, sig: sig})
						noCallee = append(noCallee, calleeless)
					}
				}
			}
			for _, mv := range t.mvals {
				if o := s.methodValueUnseen(mv); o != nil && !s.has(mv.node, o) {
					unbound = append(unbound, pending{mv.node, o})
				}
			}
		}
		if len(empty) == 0 && len(files) == 0 && len(unbound) == 0 {
			s.checkHeld()
			return
		}
		for _, site := range empty {
			s.emptied[site] = true
			s.unknownResults(site)
		}
		for _, u := range unbound {
			s.add(u.n, u.o)
		}
		for i, cs := range files {
			s.filed[filing{cs.site, cs.callback}] = true
			if !cs.callback && noCallee[i] {
				s.calleeless[cs.site] = true
			}
			s.addValueSite(cs)
		}
	}
}

func (s *state) methodValueUnseen(mv methodValue) *object {
	switch {
	case mv.bound && s.p.repoInterface(mv.iface) && !slices.ContainsFunc(s.sourceObjects(mv.recv), dispatchable):
		return s.p.obj(objKey{kind: objUnknown, why: "a method value of an interface value that holds no dynamic type the walk can see"})
	case !slices.ContainsFunc(s.objects(mv.node), callable):
		return s.p.obj(objKey{kind: objUnknown, why: "a method value that holds no method the walk can see"})
	}
	return nil
}

func (s *state) checkHeld() {
	for _, fn := range s.reachable() {
		t := s.p.template(fn)
		for _, site := range t.calls {
			if s.holdsNothing(site) {
				defect("a fixpoint of %s reached the call %s in %s, which holds neither a candidate source nor an unknown", s.bin.id, site.callExpr(), site.holder.name(s.p.fset))
			}
		}
		for _, mv := range t.mvals {
			if !slices.ContainsFunc(s.objects(mv.node), callable) {
				defect("a fixpoint of %s reached a method value of %s in %s, which holds neither a method nor an unknown", s.bin.id, mv.method.FullName(), fn.name(s.p.fset))
			}
		}
	}
}

func (s *state) holdsNothing(site *callSite) bool {
	return !s.isEmptied(site) && (s.noCallable(site) || s.emptyRecv(site))
}

func (s *state) noCallable(site *callSite) bool {
	return !slices.ContainsFunc(s.siteCallees(site), callable)
}

func (s *state) emptyRecv(site *callSite) bool {
	return site.iface != nil && s.p.repoInterface(site.iface) && !slices.ContainsFunc(s.sourceObjects(site.recv), dispatchable)
}

func (s *state) recvUnseen(site *callSite) bool {
	if s.emptyRecv(site) {
		return true
	}
	if site.iface == nil || !s.p.repoInterface(site.iface) {
		return false
	}
	return slices.ContainsFunc(s.sourceObjects(site.recv), func(o *object) bool { return o.kind == objUnknown || o.kind == objMade })
}

func (s *state) isEmptied(site *callSite) bool {
	for l := s; l != nil; l = l.parent {
		if l.emptied[site] {
			return true
		}
	}
	return false
}

func (s *state) unknownResults(site *callSite) {
	unknown := s.p.unknown(site.call.Pos(), place{}, "a result of a call that does not resolve")
	for i, r := range site.results {
		for _, n := range []*node{r, site.resElems[i]} {
			s.add(n, unknown)
			s.addUnseenSocket(n, unknown)
			s.socketResult(site, n, "", nil)
		}
	}
}

func (s *state) isFiled(f filing) bool {
	for l := s; l != nil; l = l.parent {
		if l.filed[f] {
			return true
		}
	}
	return false
}

func (s *state) reachesNoCallee(site *callSite) bool {
	s.track.site(site)
	for l := s; l != nil; l = l.parent {
		if l.calleeless[site] {
			return true
		}
	}
	return s.emptyRecv(site) || s.noCallable(site)
}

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
	unseen := !slices.ContainsFunc(objs, callable)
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
		s.addCallee(site, src)
	}
}

func (s *state) addCallee(site *callSite, src source) {
	if src.obj != nil {
		s.dispatch(site, src.obj)
		return
	}
	s.sites[src.node] = append(s.sites[src.node], site)
	for _, o := range s.objects(src.node) {
		s.dispatch(site, o)
	}
}

func (s *state) hasRuntimeType(t types.Type) bool {
	for l := s; l != nil; l = l.parent {
		if l.rtypes[t] {
			return true
		}
	}
	return false
}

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
		f, field, recv := s.p.methodOf(c.typ, iface.Method(i))
		switch {
		case field != nil:
			s.promote(promotedUse{field: field, method: f, holder: holder})
		case recv != nil:
			s.escape(s.p.boundTo(f, recv), escapeTo{holder: holder})
		case f != nil:
			s.bindReceiver(f, c.value)
			s.escape(s.p.funcObj(f), escapeTo{holder: holder})
		}
	}
}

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
			s.methodValueObject(mv, src.obj)
			continue
		}
		s.mvRecvs[src.node] = append(s.mvRecvs[src.node], mv)
		for _, o := range s.objects(src.node) {
			s.methodValueObject(mv, o)
		}
	}
}

func (s *state) methodValueObject(mv methodValue, o *object) {
	switch o.kind {
	case objType:
		s.methodValueDispatch(mv, o.typ)
	case objUnknown, objMade:
		if !s.p.repoInterface(mv.iface) {
			return
		}
		why := "a method value of an interface value code outside the repository made, whose dynamic type the walk cannot see"
		if o.kind == objUnknown {
			why = "a method value of an interface value whose dynamic type the walk cannot see: " + o.why
		}
		var at place
		if len(o.places) > 0 {
			at = o.places[0]
		}
		s.add(mv.node, s.p.obj(objKey{kind: objUnknown, why: why, at: at}))
	}
}

func (p *program) implementation(t, ifaceType types.Type, m *types.Func) (f *types.Func, field, recv *types.Var) {
	iface, ok := ifaceType.Underlying().(*types.Interface)
	if !ok || !p.implements(t, ifaceType, iface) {
		return nil, nil, nil
	}
	return p.methodOf(t, m)
}

type implKey struct{ t, iface types.Type }

func (p *program) implements(t, ifaceType types.Type, iface *types.Interface) bool {
	return cached(&p.memoMu, p.implemented, implKey{p.intern(t), p.intern(ifaceType)}, func() bool { return types.Implements(t, iface) })
}

func (s *state) ifaceDispatch(site *callSite, t types.Type) {
	switch f, field, recv := s.p.implementation(t, site.iface, site.method); {
	case field != nil:
		s.promote(promotedUse{field: field, method: f, site: site})
	case recv != nil:
		s.dispatch(site, s.p.boundTo(f, recv))
	case f != nil:
		s.dispatch(site, s.p.funcObj(f))
	}
}

func (s *state) methodValueDispatch(mv methodValue, t types.Type) {
	f, field, recv := s.p.implementation(t, mv.iface, mv.method)
	switch {
	case field != nil:
		s.promote(promotedUse{field: field, method: f, mv: mv.node})
		return
	case f == nil:
		return
	}
	key := mvKey{mv.node, f, recv}
	for l := s; l != nil; l = l.parent {
		if l.mvDispatched[key] {
			return
		}
	}
	s.mvDispatched[key] = true
	if recv != nil {
		s.add(mv.node, s.p.boundTo(f, recv))
		return
	}
	s.add(mv.node, s.p.funcObj(f))
	s.bindReceiver(f, mv.recv)
}

type promotedUse struct {
	field  *types.Var
	method *types.Func
	site   *callSite
	mv     *node
	holder *funcNode
}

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

func (s *state) applyPromoted(u promotedUse, o *object) {
	callee := o
	switch o.kind {
	case objType:
		f, inner, recv := s.p.methodOf(o.typ, u.method)
		switch {
		case inner != nil:
			s.promote(promotedUse{field: inner, method: f, site: u.site, mv: u.mv, holder: u.holder})
			return
		case f == nil:
			return
		case recv != nil:
			callee = s.p.boundTo(f, recv)
		default:
			s.bindReceiver(f, []source{{node: s.p.varNode(u.field)}})
			callee = s.p.funcObj(f)
		}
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
			s.enter(site, body, o.recv)
		} else {
			s.outside(site, o.fn, o.recv)
		}
	case objLit:
		s.enter(site, o.lit, nil)
	case objMade:
		s.callMade(site, o.site)
	case objUnknown:
		s.unknownResults(site)
		s.escapeArgs(site, escapeTo{holder: site.holder, via: site})
	}
}

func (s *state) enter(site *callSite, body *funcNode, bound *node) {
	s.edge(site.holder, body)
	s.activate(body)
	if body.sig == nil {
		return
	}
	args, argTypes, recv, recvType := site.args, site.argTypes, site.recv, site.recvType
	params := body.sig.Params()
	sig := calleeSig(site)
	switch {
	case bound != nil:
		recv, recvType = []source{s.boundValue(bound)}, bound.typ
	case body.sig.Recv() != nil && !site.hasRecv && sig != nil && sig.Params().Len() == params.Len()+1 && len(args) > 0:
		args, argTypes, recv, recvType = args[1:], argTypes[1:], args[0], argTypes[0]
	}
	var generic *object
	unseen := func(n *node) {
		if generic == nil {
			generic = s.p.unknown(site.call.Pos(), place{}, "a value that a call of %s passes through a type parameter (SSA call across a generic function's instance)", body.name(s.p.fset))
		}
		s.add(n, generic)
		s.addUnseenSocket(n, generic)
	}
	elems := func(declared, actual types.Type) {
		for _, e := range typeParamElems(declared, actual, nil, nil) {
			if n := s.p.elemNodeOf(s.p.intern(e)); n != nil {
				unseen(n)
			}
		}
	}
	for i := range params.Len() {
		v := params.At(i)
		if body.sig.Variadic() && i == params.Len()-1 {
			if site.ellipsis {
				if i < len(argTypes) {
					elems(v.Type(), argTypes[i])
				}
				continue
			}
			elem := s.p.elemNode(containerElem(v.Type()))
			for j := i; j < len(args); j++ {
				elems(containerElem(v.Type()), argTypes[j])
				for _, src := range args[j] {
					s.addFlow(src, elem)
				}
			}
			continue
		}
		if i >= len(args) {
			continue
		}
		elems(v.Type(), argTypes[i])
		if !s.p.tracked(v.Type()) {
			continue
		}
		pn := s.p.varNode(v)
		for _, src := range args[i] {
			s.addFlow(src, pn)
		}
		if len(args[i]) == 0 && isTypeParam(argTypes[i]) {
			unseen(pn)
		}
	}
	if r := body.sig.Recv(); r != nil {
		elems(r.Type(), recvType)
		if s.p.tracked(r.Type()) {
			for _, src := range recv {
				s.addFlow(src, s.p.varNode(r))
			}
			if len(recv) == 0 && isTypeParam(recvType) {
				unseen(s.p.varNode(r))
			}
		}
	}
	results := body.sig.Results()
	for i, r := range site.results {
		switch {
		case r == nil:
		case i < len(body.results) && body.results[i] != nil:
			s.addFlow(source{node: body.results[i]}, r)
		default:
			unseen(r)
		}
		if sig != nil && i < results.Len() && i < sig.Results().Len() {
			elems(results.At(i).Type(), sig.Results().At(i).Type())
		}
	}
}

func isTypeParam(t types.Type) bool {
	_, ok := types.Unalias(t).(*types.TypeParam)
	return ok
}

func typeParamElems(x, y types.Type, seen []*types.Named, out []types.Type) []types.Type {
	if x == nil || y == nil {
		return out
	}
	for _, t := range []types.Type{x, y} {
		if n, ok := types.Unalias(t).(*types.Named); ok {
			if slices.Contains(seen, n.Origin()) {
				return out
			}
			seen = append(seen, n.Origin())
		}
	}
	pair := func(ex, ey types.Type) {
		switch {
		case isTypeParam(ex) && !isTypeParam(ey):
			out = append(out, ey)
		case isTypeParam(ey) && !isTypeParam(ex):
			out = append(out, ex)
		case !isTypeParam(ex):
			out = typeParamElems(ex, ey, seen, out)
		}
	}
	switch ux := x.Underlying().(type) {
	case *types.Pointer:
		if uy, ok := y.Underlying().(*types.Pointer); ok {
			return typeParamElems(ux.Elem(), uy.Elem(), seen, out)
		}
	case *types.Slice:
		if uy, ok := y.Underlying().(*types.Slice); ok {
			pair(ux.Elem(), uy.Elem())
		}
	case *types.Array:
		if uy, ok := y.Underlying().(*types.Array); ok {
			pair(ux.Elem(), uy.Elem())
		}
	case *types.Chan:
		if uy, ok := y.Underlying().(*types.Chan); ok {
			pair(ux.Elem(), uy.Elem())
		}
	case *types.Map:
		if uy, ok := y.Underlying().(*types.Map); ok {
			pair(ux.Key(), uy.Key())
			pair(ux.Elem(), uy.Elem())
		}
	}
	return out
}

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

func (s *state) outside(site *callSite, fn *types.Func, bound *node) {
	natsCall := fn.Pkg() != nil && isNATSPackage(fn.Pkg().Path())
	in := s.natsInputs(site)
	if bound != nil && isNATS(bound.typ) {
		in = append(in, source{node: bound})
	}
	op := s.p.socketOp(fn)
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
			s.socketResult(site, r, op, bound)
		}
		if e := site.resElems[i]; e != nil {
			if isNATS(e.typ) && !isFunc(e.typ) {
				for _, src := range in {
					s.addFlow(src, e)
				}
			} else {
				s.add(e, s.p.made(fn, site))
				s.socketResult(site, e, op, bound)
			}
		}
	}
	to := escapeTo{holder: site.holder, via: site}
	if natsCall {
		to.call = site
	}
	s.escapeArgs(site, to)
}

func (s *state) socketResult(site *callSite, r *node, op string, bound *node) {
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
	if bound != nil {
		s.addSockFlow(source{node: bound}, r)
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

func (s *state) addUnseenSocket(n *node, unknown *object) {
	if n != nil && s.bin.couldHoldSocket(n.typ) {
		s.add(n, s.p.socket("a value the walk cannot see: "+unknown.why))
	}
}

func (s *state) callMade(site, maker *callSite) {
	made := s.p.made(nil, site)
	for i, r := range site.results {
		for _, n := range []*node{r, site.resElems[i]} {
			s.add(n, made)
			s.socketResult(site, n, "", nil)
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

func (s *state) escape(o *object, to escapeTo) {
	body := s.p.bodyOf(o)
	if body == nil {
		if o.kind == objFunc && s.p.inRepo(o.fn.Pkg()) {
			s.hand(to.holder, handedFunc{via: to.via, fn: o.fn})
		}
		return
	}
	s.edge(to.holder, body)
	key := escapeKey{body, to.call, to.via, o.recv}
	for l := s; l != nil; l = l.parent {
		if l.escaped[key] {
			return
		}
	}
	s.escaped[key] = true
	if o.recv != nil {
		s.bindReceiver(o.fn, []source{s.boundValue(o.recv)})
	}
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
			}
			for _, mv := range l.mvRecvs[w.n] {
				s.methodValueObject(mv, w.o)
			}
		}
	}
}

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
			h.fields = append(h.fields, h.p.field(t, i))
			h.add(u.Field(i).Type())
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
