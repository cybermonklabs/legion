//go:build ignore

package main

import (
	"fmt"
	"go/types"
	"maps"
	"slices"
)

type state struct {
	p          *program
	bin        *binary
	parent     *state
	candidates bool

	cells      cells
	reach      map[*funcNode]bool
	order      []*funcNode
	edges      map[*funcNode]map[*funcNode]bool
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
	placed     map[place][]*object
	work       []*cell
	track      *consulted
	settled    []*baseReads
	next       map[*funcNode][]*funcNode
	writes     writeIndex
}

type objectSet struct {
	pages []*[8]uint64
}

func (s *objectSet) has(o *object) bool {
	page := o.id >> 9
	return s != nil && page < len(s.pages) && s.pages[page] != nil && s.pages[page][o.id>>6&7]&(1<<(o.id&63)) != 0
}

func (s *objectSet) add(o *object) {
	page := o.id >> 9
	if page >= len(s.pages) {
		s.pages = append(s.pages, make([]*[8]uint64, page+1-len(s.pages))...)
	}
	if s.pages[page] == nil {
		s.pages[page] = &[8]uint64{}
	}
	s.pages[page][o.id>>6&7] |= 1 << (o.id & 63)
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
		reach:      map[*funcNode]bool{},
		edges:      map[*funcNode]map[*funcNode]bool{},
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
		if c := l.cells.at(n); c != nil && c.has(o) {
			return true
		}
	}
	return false
}

func (s *state) sourceObjects(srcs []source) []*object { return s.onlyOf(srcs, everything) }

func (s *state) onlyOf(srcs []source, k part) []*object {
	if len(srcs) == 1 && srcs[0].obj == nil {
		return s.only(srcs[0].node, k)
	}
	var out []*object
	for _, src := range srcs {
		if src.obj == nil {
			out = append(out, s.only(src.node, k)...)
		} else if k.holds(src.obj) {
			out = append(out, src.obj)
		}
	}
	return out
}

func (s *state) add(n *node, objects ...*object) {
	if n == nil {
		return
	}
	above := make([]*cell, 0, 4)
	for l := s.parent; l != nil; l = l.parent {
		if c := l.cells.at(n); c != nil {
			above = append(above, c)
		}
	}
	own := s.cells.at(n)
	iface := types.IsInterface(n.typ)
	for _, o := range objects {
		if (n.socketOnly && !o.socketLike()) || (o.kind == objType && !iface) || (own != nil && own.has(o)) || anyHolds(above, o) {
			continue
		}
		if own == nil {
			own = s.cells.of(n)
		}
		own.hold(o)
		s.queue(own)
	}
}

func (s *state) queue(c *cell) {
	if !c.queued {
		c.queued = true
		s.work = append(s.work, c)
	}
}

func (s *state) addFlow(from source, to *node) {
	if to == nil {
		defect("a fixpoint of %s moved a value into no location", s.bin.id)
	}
	s.cells.of(to).flowedInto = true
	if to.socketOnly {
		s.addSockFlow(from, to)
		return
	}
	if from.obj != nil {
		s.add(to, from.obj)
		return
	}
	c := s.cells.of(from.node)
	c.copies = append(c.copies, to)
	s.pour(from.node, to, everything)
}

func (s *state) addSockFlow(from source, to *node) {
	if to == nil {
		defect("a fixpoint of %s moved a value into no location", s.bin.id)
	}
	s.cells.of(to).flowedInto = true
	if from.obj != nil {
		if from.obj.socketLike() {
			s.add(to, from.obj)
		}
		return
	}
	c := s.cells.of(from.node)
	c.sockFlows = append(c.sockFlows, to)
	s.pour(from.node, to, sockets)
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
	if next, ok := s.next[from]; ok {
		return next
	}
	var above []*funcNode
	if s.parent != nil {
		above = s.parent.successors(from)
	}
	own := s.edges[from]
	if len(own) == 0 {
		return above
	}
	out := slices.AppendSeq(slices.Grow([]*funcNode(nil), len(above)+len(own)), maps.Keys(own))
	out = append(out, above...)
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
	for _, o := range s.onlyOf([]source{use.src}, funcs) {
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

func isUnknown(o *object) bool { return o.kind == objUnknown }

type owed struct {
	site            *callSite
	noCallee        bool
	empty, callback string
	files           []candidateSite
}

func (o owed) any() bool {
	return o.empty != "" || o.callback != "" || len(o.files) > 0
}

func (s *state) owedAt(site *callSite) owed {
	if s.bin.zeroCallee(site) {
		return owed{}
	}
	callees := s.siteCallees(site)
	o := owed{site: site, noCallee: !slices.ContainsFunc(callees, callable)}
	switch {
	case s.isEmptied(site):
	case o.noCallee:
		o.empty = "callee holds no value the walk can see"
	case s.recvUnseen(site):
		o.empty = "receiver holds no dynamic type the walk can see"
	}
	sig := s.unseenCallback(site)
	if sig != nil && s.callbackReason(site) == "" {
		o.callback = "callback holds no value the walk can see"
	}
	if !s.candidates {
		return o
	}
	if sig != nil && !s.isFiled(filing{site, true}) {
		o.files = append(o.files, candidateSite{site: site, sig: sig, callback: true})
	}
	if site.iface == nil && (o.noCallee || slices.ContainsFunc(callees, isUnknown)) && !s.isFiled(filing{site, false}) {
		if sig := calleeSig(site); sig != nil {
			o.files = append(o.files, candidateSite{site: site, sig: sig})
		}
	}
	return o
}

func (s *state) unsettled() []*funcNode {
	if s.settled == nil {
		return s.reachable()
	}
	seed := s.settled[len(s.settled)-1]
	due := seed.dueIn(s)
	var layer []*funcNode
	if len(s.settled) > 1 {
		above := s.settled[0]
		for i, again := range above.dueIn(s) {
			fn := above.bodies[i]
			if at, ok := seed.at[fn]; ok {
				due[at] = again
			} else if again {
				layer = append(layer, fn)
			}
		}
	}
	var out []*funcNode
	for i, fn := range seed.bodies {
		if due[i] {
			out = append(out, fn)
		}
	}
	return append(append(out, layer...), s.order...)
}

func (s *state) settle() {
	for {
		s.solve()
		var due []owed
		for _, fn := range s.unsettled() {
			for _, site := range s.p.template(fn).calls {
				o := s.owedAt(site)
				if o.callback != "" {
					s.unseenCbs[site] = "its " + o.callback
				}
				if o.empty != "" || len(o.files) > 0 {
					due = append(due, o)
				}
			}
		}
		if len(due) == 0 {
			s.checkRoles()
			return
		}
		for _, o := range due {
			if o.empty != "" {
				s.emptied[o.site] = "its " + o.empty
				s.unknownResults(o.site)
			}
		}
		for _, o := range due {
			for _, cs := range o.files {
				s.filed[filing{cs.site, cs.callback}] = true
				if !cs.callback && o.noCallee {
					s.calleeless[cs.site] = true
				}
				s.addValueSite(cs)
			}
		}
	}
}

func (s *state) checkRoles() {
	for _, fn := range s.unsettled() {
		for _, site := range s.p.template(fn).calls {
			if role := s.unaccounted(site); role != "" {
				defect("a fixpoint of %s reached the call %s in %s, whose %s", s.bin.id, site.callExpr(), site.holder.name(s.p.fset), role)
			}
		}
	}
}

func (s *state) unaccounted(site *callSite) string {
	if s.bin.zeroCallee(site) {
		return ""
	}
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
	return slices.ContainsFunc(s.onlyOf(site.recv, values), func(o *object) bool { return o.kind == objUnknown || o.kind == objMade })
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
	if s.bin.zeroCallee(site) {
		return false
	}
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
			c := s.cells.of(src.node)
			c.recvSites = append(c.recvSites, site)
			for _, o := range s.only(src.node, typed) {
				s.ifaceDispatch(site, o.typ)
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
	c := s.cells.of(src.node)
	c.sites = append(c.sites, site)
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
		target := s.bin.methodBody(c.typ, iface.Method(i))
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
	v := s.p.paramVar(body, 0)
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
	if o := s.p.targetObj(s.bin.methodBody(t, site.method)); o != nil {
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
		v := s.p.paramVar(body, i)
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
		c := s.cells.of(src.node)
		c.quiets = append(c.quiets, q)
		for _, o := range s.objects(src.node) {
			s.quietObject(o, q)
		}
	}
}

func (s *state) quietObject(o *object, q *quietEdge) {
	var why string
	switch {
	case o.socketLike():
		s.add(q.to, o)
		return
	case o.kind == objMade, o.kind == objType && !s.p.carries(o.typ):
		return
	case o.kind == objType:
		why = fmt.Sprintf("%s, whose dynamic type %s can hold a function, a NATS value or a socket", q.text, typeText(o.typ))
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
	c := s.cells.of(src.node)
	c.escs = append(c.escs, to)
	for _, o := range s.only(src.node, to.part()) {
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
	params := body.sig.Params().Len()
	receivers := len(body.fn.Params) - params
	for i := range params {
		v := s.p.paramVar(body, receivers+i)
		var target *node
		switch {
		case body.sig.Variadic() && i == params-1:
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
		c := s.work[len(s.work)-1]
		s.work = s.work[:len(s.work)-1]
		c.queued = false
		added, shares := c.held[c.passed:], c.unpassed
		c.passed, c.unpassed = len(c.held), nil
		if len(added) > 0 {
			s.pass(c.n, pending{objects: added})
		}
		for _, f := range shares {
			if slices.Contains(c.shares, f) {
				s.pass(c.n, pending{f: f})
			}
		}
	}
}

func (s *state) pass(n *node, w pending) {
	parts := [typed + 1]pending{everything: w, sockets: w.part(sockets), funcs: w.part(funcs), typed: w.part(typed)}
	for l := s; l != nil; l = l.parent {
		c := l.cells.at(n)
		if c == nil {
			continue
		}
		for _, to := range c.copies {
			s.move(w, to)
		}
		for _, to := range c.sockFlows {
			s.move(parts[sockets], to)
		}
		for _, site := range c.sites {
			for _, o := range w.all() {
				s.dispatch(site, o)
			}
		}
		for _, to := range c.escs {
			for _, o := range parts[to.part()].all() {
				s.escape(o, to)
			}
		}
		for _, q := range c.quiets {
			for _, o := range w.all() {
				s.quietObject(o, q)
			}
		}
		for _, site := range c.recvSites {
			for _, o := range parts[typed].all() {
				s.ifaceDispatch(site, o.typ)
			}
		}
	}
}

type heldTypes struct {
	p        *program
	seen     map[types.Type]bool
	fields   []*types.Var
	elems    []types.Type
	ifaces   map[types.Type]bool
	all      []types.Type
	referred []*node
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

func assignableTo(t types.Type, ifaces []types.Type) bool {
	return slices.ContainsFunc(ifaces, func(i types.Type) bool { return types.AssignableTo(t, i) })
}

func (b *binary) placesOf(n *node) []place {
	switch {
	case n.v != nil && b.taken.vars[n.v]:
		return b.p.lostPlaces(varPlace(n.v))
	case n.v != nil:
		return []place{varPlace(n.v)}
	case n.elem && b.taken.elems[n.typ]:
		return b.p.lostPlaces(place{kind: placeElement, t: n.typ})
	case n.elem:
		return []place{{kind: placeElement, t: n.typ}}
	}
	return nil
}
