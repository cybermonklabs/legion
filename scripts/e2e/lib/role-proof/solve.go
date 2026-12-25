//go:build ignore

package main

import (
	"cmp"
	"fmt"
	"go/types"
	"maps"
	"slices"
	"sync"
)

type state struct {
	p          *program
	bin        *binary
	parent     *state
	candidates bool

	pts        map[*node]map[*object]bool
	held       map[*node][]*object
	reach      map[*funcNode]bool
	order      []*funcNode
	edges      map[*funcNode]map[*funcNode]bool
	copies     map[*node][]*node
	sockFlows  map[*node][]*node
	sites      map[*node][]*callSite
	recvSites  map[*node][]*callSite
	escs       map[*node][]escapeTo
	quiets     map[*node][]*quietEdge
	ifaceSites map[string][]*callSite
	rtypes     map[types.Type]bool
	byMethod   map[string][]types.Type
	retyped    []conversion
	dispatched map[siteObject]bool
	callees    map[*callSite][]*object
	escaped    map[escapeKey]bool
	escapedVia map[*callSite][]*funcNode
	handed     map[*funcNode][]handedFunc
	madeCalls  map[*callSite][]*funcNode
	startsMemo map[*funcNode]bool
	usesSeen   map[valueUse]bool
	valueUses  map[types.Type][]valueUse
	valueSites map[types.Type][]candidateSite
	callbacks  map[*callSite][]source
	filed      map[filing]bool
	calleeless map[*callSite]bool
	emptied    map[*callSite]string
	unseenCbs  map[*callSite]string
	// startSites is each call site this state gave a callee that starts a synctest bubble.
	startSites []*callSite
	settled    bool
	// placed is the seed's binary.placedObjects; a state above the seed reads its root's.
	placed    map[place][]*object
	placeOnce sync.Once
	place     map[*funcNode]int
	work      []pending
	track     *consulted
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

type escapeTo struct {
	holder *funcNode
	call   *callSite
	via    *callSite
	iface  types.Type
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
		p:          b.p,
		bin:        b,
		parent:     parent,
		pts:        map[*node]map[*object]bool{},
		held:       map[*node][]*object{},
		reach:      map[*funcNode]bool{},
		edges:      map[*funcNode]map[*funcNode]bool{},
		copies:     map[*node][]*node{},
		sockFlows:  map[*node][]*node{},
		sites:      map[*node][]*callSite{},
		recvSites:  map[*node][]*callSite{},
		escs:       map[*node][]escapeTo{},
		quiets:     map[*node][]*quietEdge{},
		ifaceSites: map[string][]*callSite{},
		rtypes:     map[types.Type]bool{},
		byMethod:   map[string][]types.Type{},
		dispatched: map[siteObject]bool{},
		callees:    map[*callSite][]*object{},
		escaped:    map[escapeKey]bool{},
		escapedVia: map[*callSite][]*funcNode{},
		handed:     map[*funcNode][]handedFunc{},
		madeCalls:  map[*callSite][]*funcNode{},
		startsMemo: map[*funcNode]bool{},
		usesSeen:   map[valueUse]bool{},
		valueUses:  map[types.Type][]valueUse{},
		valueSites: map[types.Type][]candidateSite{},
		callbacks:  map[*callSite][]source{},
		filed:      map[filing]bool{},
		calleeless: map[*callSite]bool{},
		emptied:    map[*callSite]string{},
		unseenCbs:  map[*callSite]string{},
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

// add puts o in n's location. A location the walk follows for its socket values alone takes
// socket values and NATS connections alone, and a type's tag, which tells an interface value's
// dynamic type, stays in locations of an interface type: a method of a function type entered
// through an interface takes the function as its receiver, not the tag.
func (s *state) add(n *node, o *object) {
	if n == nil || (n.socketOnly && !o.socketLike()) || (o.kind == objType && !types.IsInterface(n.typ)) || s.has(n, o) {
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
		defect("a fixpoint of %s moved a value into no location", s.bin.id)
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
		defect("a fixpoint of %s moved a value into no location", s.bin.id)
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

func (s *state) root() *state {
	for s.parent != nil {
		s = s.parent
	}
	return s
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
	switch t := s.bin.unlinked(fn); {
	case t == fn.pkg:
		defect("a fixpoint of %s entered %s, of %s, which the binary does not link", s.bin.id, fn.name(s.p.fset), t.id)
	case t != nil:
		defect("a fixpoint of %s entered %s, which takes types of %s, which the binary does not link", s.bin.id, fn.name(s.p.fset), t.id)
	}
	if fn.fn != nil && generic(fn.fn) {
		defect("a fixpoint of %s entered the generic body of %s, which runs only as its instances", s.bin.id, fn.name(s.p.fset))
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
	for _, src := range t.escapes {
		s.addEscape(src, escapeTo{holder: fn})
	}
	for i := range t.quiets {
		s.addQuiet(&t.quiets[i])
	}
	for _, r := range t.retypes {
		s.addEscape(r.src, escapeTo{holder: fn, iface: r.iface})
	}
	for _, r := range t.unseen {
		if r.v != nil && !s.bin.taken.vars[r.v] {
			s.addFlow(source{node: r.vn}, r.node)
			continue
		}
		s.add(r.node, r.unknown)
		s.addUnseenSocket(r.node, r.unknown)
		for _, o := range s.root().placed[r.unknown.at] {
			s.add(r.node, o)
		}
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

// settle solves the flows, then records, in every state, the reason of each role of a reached call
// that does not resolve: a call whose callee holds no value, or whose receiver of a method of an
// interface the repository declares holds no dynamic type the walk can see, is emptied, which makes
// its results unknown, and a synctest start whose callback the walk cannot see records that. A
// state with candidates also files each such call and callback, and each call through an unknown,
// with the values of its signature, and solves again until no round adds one.
func (s *state) settle() {
	for {
		s.solve()
		var empty []*callSite
		var reasons []string
		var files []candidateSite
		var noCallee []bool
		for _, site := range s.settleSites() {
			calleeless := s.noCallable(site)
			if !s.isEmptied(site) {
				switch {
				case calleeless:
					empty, reasons = append(empty, site), append(reasons, "its callee holds no value the walk can see")
				case s.recvUnseen(site):
					empty, reasons = append(empty, site), append(reasons, "its receiver holds no dynamic type the walk can see")
				}
			}
			sig := s.unseenCallback(site)
			if sig != nil && s.callbackReason(site) == "" {
				s.unseenCbs[site] = "its callback holds no value the walk can see"
			}
			if !s.candidates {
				continue
			}
			if sig != nil && !s.isFiled(filing{site, true}) {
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
		if len(empty) == 0 && len(files) == 0 {
			s.checkRoles()
			s.settled = true
			return
		}
		for i, site := range empty {
			s.emptied[site] = reasons[i]
			s.unknownResults(site)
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

// checkRoles is the guard after settling. It reads each role of each reached call again, apart from
// settling's own rounds: a callee and a receiver of a method of an interface the repository
// declares that hold no value the walk enters, follows outside the repository or names an unknown
// for, and a synctest start's callback the walk cannot see, each have the reason settling recorded
// for them. A type tag is never a callee. An unexplained absence is a runner defect.
func (s *state) checkRoles() {
	for _, site := range s.settleSites() {
		if role := s.unaccounted(site); role != "" {
			defect("a fixpoint of %s reached the call %s in %s, whose %s", s.bin.id, site.callExpr(), site.holder.name(s.p.fset), role)
		}
	}
}

// settleSites is each call site whose roles settling and its guard read in s, in the order of
// s.reachable() and of each body's calls: every site of a body that s, or a state below it that has
// not settled, reached; and each site of a body a settled state reached whose roles those states
// changed: a site they gave a callee, a site whose receiver location they added a value to, and a
// site whose callee starts a synctest bubble, whose callback they may have given a value. A settled
// state only gets states above it, which add values, so any other site of its bodies reads what it
// read there, where settling recorded each of its roles.
func (s *state) settleSites() []*callSite {
	var open []*state
	settled := s
	for ; settled != nil && !settled.settled; settled = settled.parent {
		open = append(open, settled)
	}
	own := map[*funcNode]bool{}
	var sites []*callSite
	for _, l := range slices.Backward(open) {
		for _, fn := range l.order {
			own[fn] = true
			sites = append(sites, s.p.template(fn).calls...)
		}
	}
	if settled == nil {
		return sites
	}
	touched := map[*callSite]bool{}
	touch := func(site *callSite) {
		if !own[site.holder] {
			touched[site] = true
		}
	}
	for _, l := range open {
		for site := range l.callees {
			touch(site)
		}
		for n := range l.held {
			for c := s; c != nil; c = c.parent {
				for _, site := range c.recvSites[n] {
					touch(site)
				}
			}
		}
	}
	for c := s; c != nil; c = c.parent {
		for _, site := range c.startSites {
			touch(site)
		}
	}
	depth := map[*state]int{}
	holder := map[*funcNode]*state{}
	for c := settled; c != nil; c = c.parent {
		depth[c] = -len(depth)
	}
	for site := range touched {
		if holder[site.holder] == nil {
			for c := settled; c != nil; c = c.parent {
				if c.reach[site.holder] {
					holder[site.holder] = c
					break
				}
			}
		}
	}
	parents := slices.SortedFunc(maps.Keys(touched), func(x, y *callSite) int {
		hx, hy := holder[x.holder], holder[y.holder]
		return cmp.Or(cmp.Compare(depth[hx], depth[hy]), cmp.Compare(hx.placeOf(x.holder), hy.placeOf(y.holder)), cmp.Compare(x.index, y.index))
	})
	return append(parents, sites...)
}

// placeOf is fn's place in the order of s, which reached it.
func (s *state) placeOf(fn *funcNode) int {
	s.placeOnce.Do(func() {
		s.place = make(map[*funcNode]int, len(s.order))
		for i, fn := range s.order {
			s.place[fn] = i
		}
	})
	return s.place[fn]
}

func (s *state) unaccounted(site *callSite) string {
	callees := s.siteCallees(site)
	switch {
	case site.iface == nil && slices.ContainsFunc(callees, func(o *object) bool { return o.kind == objType }):
		return "callee holds a type tag"
	case s.isEmptied(site):
	case s.noCallable(site):
		return "callee holds no value the walk can see, with no recorded reason"
	case s.recvUnseen(site):
		return "receiver holds no dynamic type the walk can see, with no recorded reason"
	}
	if s.unseenCallback(site) != nil && s.callbackReason(site) == "" {
		return "callback holds no value the walk can see, with no recorded reason"
	}
	return ""
}

func (s *state) callbackReason(site *callSite) string {
	for l := s; l != nil; l = l.parent {
		if why := l.unseenCbs[site]; why != "" {
			return why
		}
	}
	return ""
}

func startIndex(fn *types.Func) int {
	if fn.Name() == "Test" {
		return 1
	}
	return 0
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
		if l.emptied[site] != "" {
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
			index = startIndex(o.fn)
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
		target := s.p.methodBody(c.typ, iface.Method(i), holder.pkg)
		o := s.p.targetObj(target)
		if o == nil {
			continue
		}
		if target.body != nil {
			s.bindReceiver(target.body, c.value)
		}
		s.escape(o, escapeTo{holder: holder})
	}
}

func (s *state) bindReceiver(body *funcNode, recv []source) {
	fn := body.fn
	if fn == nil || fn.Signature.Recv() == nil || len(fn.Params) == 0 {
		return
	}
	v := s.p.paramVar(fn, 0)
	if !s.p.tracked(v.Type()) {
		return
	}
	for _, src := range recv {
		s.addFlow(src, s.p.varNode(v))
	}
}

type implKey struct{ t, iface types.Type }

func (p *program) implements(t, ifaceType types.Type, iface *types.Interface) bool {
	return cached(&p.memoMu, p.implemented, implKey{p.intern(t), p.intern(ifaceType)}, func() bool { return types.Implements(t, iface) })
}

func (s *state) ifaceDispatch(site *callSite, t types.Type) {
	iface, ok := site.iface.Underlying().(*types.Interface)
	if !ok || !s.p.implements(t, site.iface, iface) {
		return
	}
	if o := s.p.targetObj(s.p.methodBody(t, site.method, site.holder.pkg)); o != nil {
		s.dispatch(site, o)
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
	if o.kind == objFunc && isSynctestStart(o.fn) {
		s.startSites = append(s.startSites, site)
	}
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
	fn := body.fn
	if fn == nil {
		return
	}
	all := site.args
	switch {
	case bound != nil:
		all = append([][]source{{s.boundValue(bound)}}, all...)
	case fn.Signature.Recv() != nil && site.hasRecv:
		all = append([][]source{site.recv}, all...)
	}
	last := len(fn.Params) - 1
	for i := range fn.Params {
		v := s.p.paramVar(fn, i)
		if fn.Signature.Variadic() && i == last {
			if site.ellipsis {
				if i < len(all) && s.p.tracked(v.Type()) {
					for _, src := range all[i] {
						s.addFlow(src, s.p.varNode(v))
					}
				}
				continue
			}
			elem := s.p.elemNode(containerElem(v.Type()))
			for j := i; j < len(all); j++ {
				for _, src := range all[j] {
					s.addFlow(src, elem)
				}
			}
			continue
		}
		if i >= len(all) || !s.p.tracked(v.Type()) {
			continue
		}
		pn := s.p.varNode(v)
		for _, src := range all[i] {
			s.addFlow(src, pn)
		}
	}
	for i, r := range site.results {
		switch {
		case r == nil:
		case i < len(body.results) && body.results[i] != nil:
			s.addFlow(source{node: body.results[i]}, r)
		default:
			unknown := s.p.unknown(site.call.Pos(), place{}, "a result of %s that its body keeps in no location (SSA call)", body.name(s.p.fset))
			s.add(r, unknown)
			s.addUnseenSocket(r, unknown)
		}
	}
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

func (s *state) addQuiet(q *quietEdge) {
	for _, src := range q.from {
		if src.obj != nil {
			s.quietObject(src.obj, q)
			continue
		}
		s.quiets[src.node] = append(s.quiets[src.node], q)
		for _, o := range s.objects(src.node) {
			s.quietObject(o, q)
		}
	}
}

// quietObject is what a value of error, context.Context or fmt.Stringer that holds o carries into
// a location the walk follows for its socket values alone: a socket value as itself, nothing for
// a value code outside the repository made or a dynamic type that carries nothing, and otherwise a
// value the walk cannot see.
func (s *state) quietObject(o *object, q *quietEdge) {
	var why string
	switch {
	case o.socketLike():
		s.add(q.to, o)
		return
	case o.kind == objMade, o.kind == objType && !s.p.carries(o.typ):
		return
	case o.kind == objType:
		why = fmt.Sprintf("%s, whose dynamic type %s can hold a function, a NATS value or a socket", q.text, types.TypeString(o.typ, nil))
	case o.kind == objUnknown:
		why = fmt.Sprintf("%s, which holds a value the walk cannot see", q.text)
	default:
		why = fmt.Sprintf("%s, whose dynamic value is a function", q.text)
	}
	u := s.p.unknown(q.pos, place{}, "%s", why)
	s.add(q.to, u)
	s.addUnseenSocket(q.to, u)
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
	if to.iface != nil {
		if o.kind == objType {
			if iface, ok := to.iface.Underlying().(*types.Interface); ok && s.p.implements(o.typ, to.iface, iface) {
				c := conversion{typ: o.typ, iface: to.iface}
				s.retyped = append(s.retyped, c)
				s.addConversion(c, to.holder)
			}
		}
		return
	}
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
		s.bindReceiver(body, []source{s.boundValue(o.recv)})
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
			for _, q := range l.quiets[w.n] {
				s.quietObject(w.o, q)
			}
			if w.o.kind == objType {
				for _, site := range l.recvSites[w.n] {
					s.ifaceDispatch(site, w.o.typ)
				}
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
	// all is each interface type a shared location has, with no methods or with some.
	all []types.Type
	// referred is each location an object at a shared location refers to (program.referred).
	referred []*node
	// pointers is the place of each pointer type a shared location has.
	pointers []place
}

func (h *heldTypes) add(t types.Type) {
	if t == nil || !h.first(t) {
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		if _, param := types.Unalias(t).(*types.TypeParam); param {
			break
		}
		h.all = append(h.all, t)
		if u.NumMethods() > 0 {
			if h.ifaces == nil {
				h.ifaces = map[types.Type]bool{}
			}
			h.ifaces[h.p.intern(t)] = true
		}
	case *types.Pointer:
		h.pointers = append(h.pointers, h.p.pointerPlace(u.Elem()))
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

// assignableTo is whether a value of the interface type t can be assigned to one of ifaces, so that
// a value converted to t can reach a location of that type, widened on its way or not.
func assignableTo(t types.Type, ifaces []types.Type) bool {
	return slices.ContainsFunc(ifaces, func(i types.Type) bool { return types.AssignableTo(t, i) })
}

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
