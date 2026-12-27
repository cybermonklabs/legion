//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/tools/go/types/typeutil"
)

const (
	kindSocket = iota
	kindNATS
	kindSynctest
	kindClock
	kindUnresolved
	kindClockUnresolved
	kindBubbleSocket
)

const bodylessReason = "a repository function whose body the walk cannot enter"

type item struct {
	kind     int
	pos      token.Pos
	text     string
	in       *ast.FuncDecl
	site     token.Pos
	callee   string
	reason   string
	defect   bool
	call     *callSite
	callback bool
}

func markerKind(obj types.Object) int {
	pkg := obj.Pkg()
	if pkg == nil || obj.Parent() != pkg.Scope() {
		return -1
	}
	importPath, name := pkg.Path(), obj.Name()
	switch {
	case strings.HasSuffix(importPath, "/testnats") && (strings.HasPrefix(name, "Start") || name == "URL" || name == "Connect" || name == "JetStream"):
		return kindNATS
	case strings.HasSuffix(importPath, "/bustest") && name == "HeldClient":
		return kindNATS
	case importPath == natsPath && name == "Connect":
		return kindNATS
	case importPath == "github.com/nats-io/nats-server/v2/server" && name == "NewServer":
		return kindNATS
	case importPath == "github.com/nats-io/nats-server/v2/test" && strings.HasPrefix(name, "Run"):
		return kindNATS
	case importPath == "testing/synctest" && (name == "Test" || name == "Run"):
		return kindSynctest
	case strings.HasSuffix(importPath, "/clock/clocktest") && (name == "New" || name == "Held" || name == "Fake"):
		return kindClock
	}
	return -1
}

var netSocketTypes = []string{"Conn", "Listener", "PacketConn", "TCPConn", "UDPConn", "IPConn", "UnixConn", "TCPListener", "UnixListener"}

func (p *program) socketOp(fn *types.Func) string {
	if fn.Pkg() == nil {
		return ""
	}
	name, recv := fn.Name(), recvTypeName(fn)
	operates := false
	switch fn.Pkg().Path() {
	case "net":
		if recv == "" {
			operates = strings.HasPrefix(name, "Dial") || strings.HasPrefix(name, "Listen") || strings.HasPrefix(name, "Lookup") || strings.HasPrefix(name, "File")
		} else {
			operates = slices.Contains(netSocketTypes, recv) || slices.Contains([]string{"conn", "Dialer", "ListenConfig", "Resolver"}, recv)
		}
	case "crypto/tls":
		operates = recv == "Conn" || recv == "Dialer" || (recv == "" && slices.Contains([]string{"Dial", "DialWithDialer", "Listen"}, name))
	case "net/http":
		switch recv {
		case "Client":
			operates = slices.Contains([]string{"Do", "Get", "Head", "Post", "PostForm"}, name)
		case "Transport":
			operates = name == "RoundTrip"
		case "Server":
			operates = slices.Contains([]string{"ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS", "Shutdown", "Close"}, name)
		case "":
			operates = slices.Contains([]string{"Get", "Head", "Post", "PostForm", "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS"}, name)
		}
	case "net/http/httptest":
		operates = (recv == "" && slices.Contains([]string{"NewServer", "NewTLSServer", "NewUnstartedServer"}, name)) || (recv == "Server" && (name == "Start" || name == "StartTLS"))
	}
	if !operates {
		return ""
	}
	return p.funcLabel(fn)
}

func (s *state) inProcess(conn *object) bool {
	site := conn.site
	if !slices.ContainsFunc(site.callee, func(src source) bool { return src.obj != nil && isNATSFunc(src.obj.fn, "Connect") }) {
		return false
	}
	for i := 1; i < len(site.argExprs); i++ {
		objs := s.sourceObjects(site.args[i])
		if site.ellipsis && i == len(site.argExprs)-1 && site.argElems[i] != nil {
			objs = s.objects(site.argElems[i])
		}
		if len(objs) > 0 && !slices.ContainsFunc(objs, func(o *object) bool { return o.kind != objMade || !isNATSFunc(o.fn, "InProcessServer") }) {
			return true
		}
	}
	return false
}

func (s *state) onRealConnection(srcs []source) bool {
	for _, o := range s.onlyOf(srcs, values) {
		switch o.kind {
		case objConn:
			if !s.inProcess(o) {
				return true
			}
		case objUnknown, objMade, objSocket:
			return true
		}
	}
	return false
}

func (s *state) socketCall(site *callSite, fn *types.Func, bound *node) string {
	if label := s.p.socketOp(fn); label != "" {
		return label
	}
	if fn.Pkg() == nil || !isNATSPackage(fn.Pkg().Path()) {
		return ""
	}
	switch recv := recvTypeName(fn); {
	case isNATSFunc(fn, "Connect"):
		if s.inProcess(s.p.conn(site)) {
			return ""
		}
	case recv == "Options" && fn.Name() == "Connect":
	case recv != "" && bound != nil:
		if !s.onRealConnection([]source{{node: bound}}) {
			return ""
		}
	case recv != "":
		if site.hasRecv && !s.onRealConnection(site.recv) {
			return ""
		}
	default:
		return ""
	}
	return s.p.funcLabel(fn)
}

func isNATSFunc(fn *types.Func, name string) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == natsPath && recvTypeName(fn) == "" && fn.Name() == name
}

func socketType(t types.Type) string {
	if t == nil {
		return ""
	}
	named, ok := types.Unalias(derefType(t)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	importPath, name := named.Obj().Pkg().Path(), named.Obj().Name()
	if !(importPath == "net" && slices.Contains(netSocketTypes, name)) && !(importPath == "crypto/tls" && name == "Conn") && !(importPath == natsPath && name == "Conn") {
		return ""
	}
	return types.TypeString(t, func(p *types.Package) string { return p.Name() })
}

func recvTypeName(fn *types.Func) string {
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return ""
	}
	if named, ok := types.Unalias(derefType(recv.Type())).(*types.Named); ok {
		return named.Obj().Name()
	}
	return typeText(recv.Type())
}

func (p *program) funcLabel(fn *types.Func) string {
	if label, ok := p.labels.Load(fn); ok {
		return label.(string)
	}
	label, _ := p.labels.LoadOrStore(fn, formatFuncLabel(fn))
	return label.(string)
}

func formatFuncLabel(fn *types.Func) string {
	qualifier := ""
	if fn.Pkg() != nil {
		qualifier = fn.Pkg().Name() + "."
	}
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return qualifier + fn.Name()
	}
	star := ""
	if _, ok := types.Unalias(recv.Type()).(*types.Pointer); ok {
		star = "*"
	}
	return fmt.Sprintf("(%s%s%s).%s", star, qualifier, recvTypeName(fn), fn.Name())
}

func withoutRecv(sig *types.Signature) *types.Signature {
	return types.NewSignatureType(nil, nil, nil, sig.Params(), sig.Results(), sig.Variadic())
}

type reached struct {
	helpers, nats, socket, synctest, clock     map[string]bool
	bubbleSocket, unresolved, bubbleUnresolved map[string]bool
	defect                                     map[string]bool
	bubbles                                    bool
	ev                                         map[string]map[string]*evidenceOf
}

type evidenceKey struct {
	own                    bool
	holder, bubble, callee string
	reason                 string
}

type evidenceOf struct {
	keys   map[evidenceKey]map[string]bool
	always map[evidenceKey]string
}

type heldItem struct {
	it     item
	holder *funcNode
}

type bubbleStart struct {
	holder   *funcNode
	site     *callSite
	callback []source
	expr     string
	callee   string
	sig      *types.Signature
	pos      token.Pos
}

type unresolvedCall struct {
	site    *callSite
	why     string
	reasons []string
	defect  bool
}

type bodyRead struct {
	items      []heldItem
	bubbles    []bubbleStart
	unresolved []unresolvedCall
}

type bubbleRead struct {
	items   []heldItem
	sockets []heldItem
	in      []*funcNode
}

type bubbleRef struct {
	name  string
	start token.Pos
}

type helper struct {
	label, dir string
}

type standing struct {
	from    *baseReads
	touched []bool
}

type reader struct {
	s            *state
	binary       bool
	bin          *binary
	sigs         []bubbleSig
	memos        []standing
	mu           sync.RWMutex
	bodies       map[*funcNode]*bodyRead
	bubbles      map[*callSite]*bubbleRead
	counted      map[countedCall]string
	reused, made atomic.Int64
}

func cached[K comparable, V any](mu *sync.RWMutex, cache map[K]V, key K, make func() V) V {
	mu.RLock()
	v, ok := cache[key]
	mu.RUnlock()
	if ok {
		return v
	}
	v = make()
	mu.Lock()
	defer mu.Unlock()
	if kept, ok := cache[key]; ok {
		return kept
	}
	cache[key] = v
	return v
}

func newReader(s *state) *reader {
	return &reader{s: s, bodies: map[*funcNode]*bodyRead{}, bubbles: map[*callSite]*bubbleRead{}, counted: map[countedCall]string{}}
}

func (r *reader) body(fn *funcNode) *bodyRead {
	return cached(&r.mu, r.bodies, fn, func() *bodyRead {
		for _, m := range r.memos {
			if i, ok := m.from.at[fn]; ok {
				if !m.touched[i] {
					r.reused.Add(1)
					return m.from.reads[i]
				}
				break
			}
		}
		r.made.Add(1)
		read := &bodyRead{}
		t := r.s.p.template(fn)
		for _, it := range t.items {
			read.items = append(read.items, heldItem{it, fn})
		}
		for _, site := range t.calls {
			r.s.classify(site, &read.items, &read.bubbles, &read.unresolved)
		}
		for _, h := range r.s.handedBy(fn) {
			if h.via != nil && slices.ContainsFunc(read.bubbles, func(b bubbleStart) bool { return b.site == h.via }) {
				continue
			}
			it := item{kind: kindUnresolved, callee: h.fn.FullName(), reason: bodylessReason, defect: true, call: h.via, in: fn.holder()}
			if h.via != nil {
				it.pos, it.site = h.via.call.Pos(), h.via.at()
				it.text = fmt.Sprintf("%s: hands %s, %s, to code that may call it", h.via.callExpr(), h.fn.FullName(), bodylessReason)
			} else {
				it.pos, it.site = fn.pos(), fn.pos()
				it.text = fmt.Sprintf("%s hands %s, %s, to code that may call it", fn.name(r.s.p.fset), h.fn.FullName(), bodylessReason)
			}
			read.items = append(read.items, heldItem{it, fn})
		}
		return read
	})
}

func (p *program) helper(fn *funcNode) helper {
	if h, ok := p.helpers.Load(fn); ok {
		return h.(helper)
	}
	at := p.fset.Position(fn.decl.Pos())
	h := helper{label: fmt.Sprintf("%s (%s:%d)", funcKey(fn.decl), at.Filename, at.Line), dir: path.Dir(at.Filename)}
	p.helpers.Store(fn, h)
	return h
}

func (r *reader) bubble(b bubbleStart) *bubbleRead {
	return cached(&r.mu, r.bubbles, b.site, func() *bubbleRead {
		s := r.s
		read := &bubbleRead{}
		in := b.holder.holder()
		objs := s.sourceObjects(b.callback)
		if !slices.ContainsFunc(objs, callable) {
			reason := "its callback holds no value the walk can see"
			read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: b.site.callExpr() + ": " + reason, in: in, site: b.site.at(), callee: b.expr, reason: reason, call: b.site, callback: true}, b.holder})
		}
		var queue []*funcNode
		var unseen []string
		defects := map[string]bool{}
		bodyless := func(fn *types.Func) {
			why := fn.FullName() + ", " + bodylessReason
			unseen = append(unseen, why)
			defects[noPositions(why)] = true
		}
		for _, o := range s.sourceObjects(s.callbackCandidates(b.site)) {
			switch body := s.p.bodyOf(o); {
			case body != nil:
				queue = append(queue, body)
			case o.kind == objFunc && s.p.inRepo(o.fn.Pkg()):
				bodyless(o.fn)
			}
		}
		for _, o := range objs {
			switch o.kind {
			case objLit:
				queue = append(queue, o.lit)
			case objFunc:
				if body := s.p.decls[o.fn]; body != nil {
					queue = append(queue, body)
				} else if s.p.inRepo(o.fn.Pkg()) {
					bodyless(o.fn)
				} else if label := r.s.p.socketOp(o.fn); label != "" {
					it := item{kind: kindSocket, pos: b.pos, text: label, in: in, site: b.site.at(), callee: o.fn.FullName()}
					read.items = append(read.items, heldItem{it, nil})
					read.sockets = append(read.sockets, heldItem{it, b.holder})
				}
			case objUnknown:
				unseen = append(unseen, o.why)
			case objMade:
				unseen = append(unseen, "a value code outside the repository made")
			}
		}
		if len(unseen) > 0 {
			slices.Sort(unseen)
			const cannotSee = "its callback is a value the walk cannot see, so it cannot see what runs in the bubble: "
			text := b.site.callExpr() + ": " + cannotSee + unseen[0]
			for _, why := range reasonKeys(unseen) {
				read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: text, in: in, site: b.site.at(), callee: b.expr, reason: cannotSee + why, call: b.site, callback: true,
					defect: defects[why]}, b.holder})
			}
		}
		seen := map[*funcNode]bool{}
		for len(queue) > 0 {
			fn := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if seen[fn] {
				continue
			}
			seen[fn] = true
			read.in = append(read.in, fn)
			queue = append(queue, s.successors(fn)...)
		}
		return read
	})
}

func holderName(fn *funcNode) string {
	if fn.wrapper {
		return fn.syntheticName()
	}
	pkg, _, _ := strings.Cut(fn.pkg.id, " ")
	if decl := fn.holder(); decl != nil {
		return pkg + "." + funcKey(decl)
	}
	return pkg + ": the package-level variable initializers"
}

var positions = []*regexp.Regexp{
	regexp.MustCompile(` \([^()]*\.go:[0-9]+(:[0-9]+)?\)`),
	regexp.MustCompile(` at [^ ;,()]*\.go:[0-9]+(:[0-9]+)?`),
	regexp.MustCompile(`\.go:[0-9]+(:[0-9]+)?`),
}

func noPositions(text string) string {
	for i, re := range positions {
		replace := ""
		if i == len(positions)-1 {
			replace = ".go"
		}
		text = re.ReplaceAllString(text, replace)
	}
	return text
}

func reasonKeys(whys []string) []string {
	keys := make([]string, 0, len(whys))
	for _, why := range whys {
		keys = append(keys, noPositions(why))
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (r *reader) reachOf(test *funcNode, bodies []*funcNode) reached {
	s := r.s
	found := reached{
		helpers: map[string]bool{}, nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{},
		bubbleSocket: map[string]bool{}, unresolved: map[string]bool{}, bubbleUnresolved: map[string]bool{}, defect: map[string]bool{},
		ev: map[string]map[string]*evidenceOf{"real_nats": {}, "unresolved": {}, "synctest_socket": {}, "synctest_unresolved": {}},
	}
	fset := s.p.fset
	testDir := ""
	if test != nil {
		testDir = path.Dir(fset.Position(test.decl.Pos()).Filename)
	}
	items := make([][]heldItem, 0, len(bodies)+1)
	var more []heldItem
	var bubbles []bubbleStart
	var unresolved []unresolvedCall
	for _, fn := range bodies {
		if test != nil && fn.decl != nil && fn.decl != test.decl {
			if h := s.p.helper(fn); h.dir == testDir {
				found.helpers[h.label] = true
			}
		}
		read := r.body(fn)
		items = append(items, read.items)
		bubbles = append(bubbles, read.bubbles...)
		unresolved = append(unresolved, read.unresolved...)
	}
	found.bubbles = len(bubbles) > 0
	inBubble := map[*funcNode][]bubbleRef{}
	type bubbleItem struct {
		h      heldItem
		bubble bubbleRef
	}
	var sockets, unseenCallbacks []bubbleItem
	for _, b := range bubbles {
		read := r.bubble(b)
		ref := bubbleRef{name: holderName(b.holder) + ": " + b.callee, start: b.pos}
		for _, h := range read.items {
			if h.it.kind == kindClockUnresolved {
				unseenCallbacks = append(unseenCallbacks, bubbleItem{h, ref})
			} else {
				more = append(more, h)
			}
		}
		for _, h := range read.sockets {
			sockets = append(sockets, bubbleItem{h, ref})
		}
		for _, fn := range read.in {
			if !slices.Contains(inBubble[fn], ref) {
				inBubble[fn] = append(inBubble[fn], ref)
			}
		}
	}
	own := map[*funcNode]bool{}
	if test != nil {
		queue := []*funcNode{test}
		for len(queue) > 0 {
			fn := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if !own[fn] {
				own[fn] = true
				queue = append(queue, s.successors(fn)...)
			}
		}
	}
	seed := s
	for seed.parent != nil {
		seed = seed.parent
	}
	keyedByTest := func(holder *funcNode) bool {
		return own[holder] || (seed != s && !seed.reached(holder))
	}
	hidden := map[*callSite]bool{}
	var index *sigIndex
	for _, u := range unresolved {
		if inBubble[u.site.holder] != nil {
			continue
		}
		c := ""
		switch {
		case r.binary:
			c = hiddenBySig(r.sigs, u.site)
		case seed == s || keyedByTest(u.site.holder):
			if index == nil {
				index = s.p.sigIndexOf(bodies)
			}
			c = s.hiddenBubble(u.site, index)
		default:
			c = r.bin.seedHiddenBubble(u.site)
		}
		if c != "" {
			hidden[u.site] = true
			const hides = "%s; %s, a function used as a value with this call's signature, reaches testing/synctest's Test or Run, so the call may start a bubble the walk cannot see"
			text := u.site.callExpr() + ": " + fmt.Sprintf(hides, u.why, c)
			for _, why := range u.reasons {
				more = append(more, heldItem{item{kind: kindClockUnresolved, pos: u.site.call.Pos(), text: text, in: u.site.holder.holder(), site: u.site.at(), callee: u.site.funExpr(), reason: fmt.Sprintf(hides, why, c), defect: u.defect, call: u.site}, u.site.holder})
			}
		}
	}
	record := func(list, text string, it item, holder *funcNode, bubbles []bubbleRef) {
		e := found.ev[list][text]
		if e == nil {
			e = &evidenceOf{keys: map[evidenceKey]map[string]bool{}, always: map[evidenceKey]string{}}
			found.ev[list][text] = e
		}
		byTest := keyedByTest(holder)
		var always string
		switch {
		case it.defect:
			always = "a runner defect: " + bodylessReason
		case byTest || seed == s:
			always = cached(&r.mu, r.counted, countedCall{it.call, it.callback}, func() string { return r.countedTarget(it, s) })
		default:
			always = cached(&r.bin.countedMu, r.bin.counted, countedCall{it.call, it.callback}, func() string { return r.countedTarget(it, seed) })
		}
		site := it.site
		if !site.IsValid() {
			site = it.pos
		}
		at := fset.PositionFor(site, false).String()
		key := evidenceKey{own: byTest, holder: holderName(holder), callee: noPositions(it.callee), reason: noPositions(it.reason)}
		if holder.wrapper {
			at = key.holder
		}
		occur := func(k evidenceKey, occurrence string) {
			if e.keys[k] == nil {
				e.keys[k] = map[string]bool{}
			}
			e.keys[k][occurrence] = true
			e.always[k] = firstText(e.always[k], always)
		}
		if bubbles == nil {
			occur(key, at)
			return
		}
		for _, b := range bubbles {
			key.bubble = b.name
			occur(key, fset.PositionFor(b.start, false).String()+" "+at)
		}
	}
	for _, b := range sockets {
		text := s.where(b.h.it, test)
		found.bubbleSocket[text] = true
		record("synctest_socket", text, b.h.it, b.h.holder, []bubbleRef{b.bubble})
	}
	for _, b := range unseenCallbacks {
		at := fset.Position(b.h.it.pos)
		text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, b.h.it.text)
		found.bubbleUnresolved[text] = true
		record("synctest_unresolved", text, b.h.it, b.h.holder, []bubbleRef{b.bubble})
	}
	for _, held := range append(items, more) {
		for _, h := range held {
			bubbles := inBubble[h.holder]
			inside := h.holder != nil && bubbles != nil
			switch h.it.kind {
			case kindSocket:
				found.socket[s.where(h.it, test)] = true
				if inside {
					found.bubbleSocket[s.where(h.it, test)] = true
					record("synctest_socket", s.where(h.it, test), h.it, h.holder, bubbles)
				}
			case kindBubbleSocket:
				if inside {
					found.socket[s.where(h.it, test)] = true
					found.bubbleSocket[s.where(h.it, test)] = true
					record("synctest_socket", s.where(h.it, test), h.it, h.holder, bubbles)
				}
			case kindNATS:
				found.nats[s.where(h.it, test)] = true
				record("real_nats", s.where(h.it, test), h.it, h.holder, nil)
			case kindSynctest:
				found.synctest[s.where(h.it, test)] = true
			case kindClock:
				found.clock[s.where(h.it, test)] = true
			case kindUnresolved:
				at := fset.Position(h.it.pos)
				text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, h.it.text)
				found.unresolved[text] = true
				record("unresolved", text, h.it, h.holder, nil)
				if h.it.defect && !inside && !hidden[h.it.call] {
					found.defect[text] = true
				}
				if inside {
					found.bubbleUnresolved[text] = true
					record("synctest_unresolved", text, h.it, h.holder, bubbles)
				}
			case kindClockUnresolved:
				at := fset.Position(h.it.pos)
				text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, h.it.text)
				found.bubbleUnresolved[text] = true
				record("synctest_unresolved", text, h.it, h.holder, bubbles)
			}
		}
	}
	return found
}

type countedCall struct {
	call     *callSite
	callback bool
}

func (r *reader) countedTarget(it item, st *state) string {
	if it.call == nil {
		return ""
	}
	var lost []*object
	switch {
	case it.callback:
		if i := callbackIndex(st, it.call); i >= 0 {
			lost = st.onlyOf(it.call.args[i], values)
		}
	case it.call.iface != nil:
		lost = append(st.onlyOf(it.call.recv, values), st.siteCallees(it.call)...)
	default:
		lost = st.siteCallees(it.call)
	}
	places := map[place]bool{}
	for _, o := range lost {
		if o.kind == objUnknown {
			for _, pl := range o.places {
				places[pl] = true
			}
		}
	}
	if len(places) == 0 {
		return ""
	}
	why := st.writes.first(st, places)
	if r.bin != nil {
		if shared := r.bin.sharedPlaces(places); len(shared) > 0 {
			original := r.bin.originalWrites
			why = firstText(why, original.writes.first(original, shared))
		}
	}
	return why
}

func firstText(x, y string) string {
	if x == "" || y != "" && y < x {
		return y
	}
	return x
}

type written struct {
	by, through *funcNode
	param       string
}

func (w written) text(p *program, pl place) string {
	by, at := noPositions(w.by.describe(p.fset)), noPositions(p.placeText(pl))
	if w.through == nil {
		return fmt.Sprintf("%s assigns a value to %s, where the call reads the value it calls through", by, at)
	}
	return fmt.Sprintf("%s passes a value to %s's parameter %s, which flows to %s, where the call reads the value it calls through", by, noPositions(w.through.describe(p.fset)), w.param, at)
}

type writeIndex struct {
	mu    sync.Mutex
	by    map[place]map[written]bool
	texts map[place]string
}

func (x *writeIndex) first(st writeFacts, places map[place]bool) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.by == nil {
		x.by, x.texts = writesOf(st), map[place]string{}
	}
	p, _ := st.writeContext()
	why := ""
	for pl := range places {
		text, ok := x.texts[pl]
		if !ok {
			for w := range x.by[pl] {
				text = firstText(text, w.text(p, pl))
			}
			x.texts[pl] = text
		}
		why = firstText(why, text)
	}
	return why
}

type writeFacts interface {
	writeContext() (*program, *binary)
	reached(*funcNode) bool
	siteCallees(*callSite) []*object
}

type originalWriteView struct {
	p       *program
	bin     *binary
	reach   map[*funcNode]bool
	callees map[*callSite][]*object
	writes  writeIndex
}

func (v *originalWriteView) writeContext() (*program, *binary) { return v.p, v.bin }

func (v *originalWriteView) reached(fn *funcNode) bool { return v.reach[fn] }

func (v *originalWriteView) siteCallees(site *callSite) []*object { return v.callees[site] }

func (s *state) writeContext() (*program, *binary) { return s.p, s.bin }

func writesOf(st writeFacts) map[place]map[written]bool {
	p, _ := st.writeContext()
	writes := map[place]map[written]bool{}
	add := func(pl place, w written) {
		if writes[pl] == nil {
			writes[pl] = map[written]bool{}
		}
		writes[pl][w] = true
	}
	for _, a := range p.altered {
		if !st.reached(a) {
			continue
		}
		t := p.template(a)
		for _, pl := range writtenPlaces(st, t, nil) {
			add(pl, written{by: a})
		}
		for _, site := range t.calls {
			for _, o := range st.siteCallees(site) {
				var f *funcNode
				switch o.kind {
				case objFunc:
					f = p.decls[o.fn]
				case objLit:
					f = o.lit
				}
				if f == nil || f.fn == nil {
					continue
				}
				off := 0
				if f.fn.Signature.Recv() != nil {
					off = 1
				}
				params := f.fn.Signature.Params()
				for i := range params.Len() {
					pn := p.varNodeOf(p.paramVar(f, i+off))
					if pn == nil || i >= len(site.args) {
						continue
					}
					for _, pl := range writtenPlaces(st, p.template(f), pn) {
						add(pl, written{a, f, params.At(i).Name()})
					}
				}
			}
		}
	}
	return writes
}

func writtenPlaces(st writeFacts, t *template, from *node) []place {
	_, b := st.writeContext()
	own := map[*node]*node{}
	for _, r := range t.unseen {
		if r.v != nil && !b.taken.vars[r.v] {
			own[r.node] = r.vn
		}
	}
	location := func(n *node) *node {
		if vn := own[n]; vn != nil {
			return vn
		}
		return n
	}
	reach := map[*node]bool{from: true}
	if from != nil {
		for range 2 {
			for _, f := range t.flows {
				if f.from.obj == nil && reach[location(f.from.node)] {
					reach[f.to] = true
				}
			}
		}
	}
	holds := func(srcs []source) bool {
		if from == nil {
			return true
		}
		for _, src := range srcs {
			if src.obj == nil && reach[location(src.node)] {
				return true
			}
		}
		return false
	}
	var out []place
	for _, w := range t.writes {
		if holds(w.from) {
			out = append(out, w.place)
		}
	}
	if from == nil {
		for _, n := range t.stores {
			out = append(out, b.placesOf(n)...)
		}
	}
	for _, f := range t.flows {
		if holds([]source{f.from}) {
			out = append(out, b.placesOf(f.to)...)
		}
	}
	return out
}

func callbackIndex(s *state, site *callSite) int {
	for _, o := range s.siteCallees(site) {
		if o.kind == objFunc && isSynctestStart(o.fn) {
			if o.fn.Name() == "Test" {
				return 1
			}
			return 0
		}
	}
	return -1
}

func (s *state) where(it item, test *funcNode) string {
	at := s.p.fset.Position(it.pos)
	text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, it.text)
	if it.in != nil && (test == nil || it.in != test.decl) {
		text += " in " + funcKey(it.in)
	}
	return text
}

func calleeSig(site *callSite) *types.Signature {
	if site.fnType == nil {
		return nil
	}
	sig, ok := site.fnType.Underlying().(*types.Signature)
	if !ok {
		return nil
	}
	return withoutRecv(sig)
}

type sigIndex struct {
	starts typeutil.Map
	uses   typeutil.Map
}

func (p *program) sigIndexOf(bodies []*funcNode) *sigIndex {
	index := &sigIndex{}
	for _, fn := range bodies {
		t := p.template(fn)
		for _, start := range t.starts {
			if index.starts.At(start.Type()) == nil {
				index.starts.Set(start.Type(), start)
			}
		}
		for _, use := range t.uses {
			if use.sig == nil {
				continue
			}
			prior, _ := index.uses.At(use.sig).([]valueUse)
			index.uses.Set(use.sig, append(prior, use))
		}
	}
	return index
}

func (s *state) hiddenBubble(site *callSite, index *sigIndex) string {
	sig := calleeSig(site)
	if sig == nil {
		return ""
	}
	if start, ok := index.starts.At(sig).(*types.Func); ok {
		return "testing/synctest." + start.Name()
	}
	var found *funcNode
	uses, _ := index.uses.At(sig).([]valueUse)
	for _, use := range uses {
		for _, body := range s.useBodies(use) {
			if s.startsBubble(body) && (found == nil || body.id < found.id) {
				found = body
			}
		}
	}
	if found == nil {
		return ""
	}
	return found.name(s.p.fset)
}

func (s *state) startsBubble(n *funcNode) bool {
	if found, ok := s.startsMemo[n]; ok {
		return found
	}
	seen := map[*funcNode]bool{n: true}
	queue := []*funcNode{n}
	found := false
	push := func(next *funcNode) {
		if next == nil || seen[next] {
			return
		}
		if known, ok := s.startsMemo[next]; ok {
			found = found || known
			return
		}
		seen[next] = true
		queue = append(queue, next)
	}
	visit := func(o *object) {
		switch {
		case o.kind == objFunc && isSynctestStart(o.fn):
			found = true
		case o.kind == objFunc:
			push(s.p.decls[o.fn])
		case o.kind == objLit:
			push(o.lit)
		}
	}
	for len(queue) > 0 && !found {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		t := s.p.template(fn)
		if len(t.starts) > 0 {
			found = true
			break
		}
		for _, use := range t.uses {
			for _, body := range s.useBodies(use) {
				push(body)
			}
		}
		for _, site := range t.calls {
			for _, src := range site.callee {
				if src.obj != nil {
					visit(src.obj)
				}
			}
			for l := s; l != nil; l = l.parent {
				for _, o := range l.callees[site] {
					visit(o)
				}
			}
		}
		for l := s; l != nil; l = l.parent {
			for next := range l.edges[fn] {
				push(next)
			}
		}
	}
	if found {
		s.startsMemo[n] = true
		return true
	}
	for fn := range seen {
		s.startsMemo[fn] = false
	}
	return false
}

func (s *state) classify(site *callSite, items *[]heldItem, bubbles *[]bubbleStart, unresolved *[]unresolvedCall) {
	holder := site.holder
	in := holder.holder()
	expr := site.funExpr()
	operating := map[string]bool{}
	add := func(kind int, pos token.Pos, text, callee, reason string) {
		*items = append(*items, heldItem{item{kind: kind, pos: pos, text: text, in: in, site: site.at(), callee: callee, reason: reason}, holder})
		if kind == kindSocket {
			operating[callee] = true
		}
	}
	nameOf := func(o *object) string {
		switch {
		case o.kind == objFunc:
			return o.fn.FullName()
		case o.kind == objMade && o.fn != nil:
			return "a function value " + o.fn.FullName() + " made"
		}
		return expr
	}
	callees := s.siteCallees(site)
	var unseen []string
	defect := false
	for _, o := range callees {
		switch {
		case o.kind == objUnknown:
			unseen = append(unseen, o.why)
		case o.kind == objFunc && s.p.decls[o.fn] == nil && s.p.inRepo(o.fn.Pkg()):
			unseen = append(unseen, o.fn.FullName()+", "+bodylessReason)
			defect = true
		}
		if origin := s.socketOrigin(o); origin != "" {
			add(kindBubbleSocket, site.call.Pos(), fmt.Sprintf("%s takes a socket value: %s", expr, origin), expr, "")
		}
	}
	if site.iface != nil && s.p.repoInterface(site.iface) {
		onNATS := false
		for _, o := range s.onlyOf(site.recv, values) {
			switch o.kind {
			case objUnknown:
				unseen = append(unseen, "an interface value whose dynamic type the walk cannot see: "+o.why)
			case objMade:
				unseen = append(unseen, "an interface value code outside the repository made, whose dynamic type the walk cannot see")
			case objConn:
				onNATS = onNATS || !s.inProcess(o)
			}
		}
		if onNATS {
			add(kindSocket, site.call.Pos(), site.methodName()+" on a NATS value of a connection that is not in-process", site.methodName(), "")
		}
	}
	if s.reachesNoCallee(site) && len(unseen) == 0 {
		reason := "a function value that holds no value the walk can see"
		if site.iface != nil {
			reason = "an interface value that holds no dynamic type the walk can see"
		}
		unseen = append(unseen, reason)
	}
	if len(unseen) > 0 {
		slices.Sort(unseen)
		reasons := reasonKeys(unseen)
		why := unseen[0]
		if len(reasons) > 1 {
			why += fmt.Sprintf(" (and %d more)", len(reasons)-1)
		}
		text := site.callExpr() + ": " + why
		for _, reason := range reasons {
			add(kindUnresolved, site.call.Pos(), text, expr, reason)
			it := &(*items)[len(*items)-1].it
			it.defect = defect
			it.call = site
		}
		*unresolved = append(*unresolved, unresolvedCall{site, why, reasons, defect})
	}
	callsOutside := false
	var outsideNames []string
	for _, o := range callees {
		var outside string
		switch {
		case o.kind == objMade:
			outside = "a function value made outside the repository"
		case o.kind == objUnknown:
			outside = "a function value the walk cannot see"
		case o.kind == objFunc && s.p.decls[o.fn] == nil:
			outside = s.p.funcLabel(o.fn)
		default:
			continue
		}
		callsOutside = true
		name := nameOf(o)
		outsideNames = append(outsideNames, name)
		for i, arg := range site.argExprs {
			t := site.argTypes[i]
			typeName := socketType(t)
			if typeName == "" || (isNATSConn(t) && !s.onRealConnection(site.args[i])) {
				continue
			}
			add(kindSocket, arg.Pos(), fmt.Sprintf("passes a %s to %s", typeName, outside), name, "")
		}
		if o.kind == objFunc {
			fn := o.fn
			if label := s.socketCall(site, fn, o.recv); label != "" {
				add(kindSocket, site.call.Pos(), label, name, "")
			}
			if fn.Pkg() != nil && fn.Pkg().Path() == "os/exec" && recvTypeName(fn) == "" && (fn.Name() == "Command" || fn.Name() == "CommandContext") {
				for i := range site.argExprs {
					if c := site.argConst[i]; c != nil && c.Kind() == constant.String {
						if value := constant.StringVal(c); path.Base(value) == "natsd" || path.Base(value) == "nats-server" {
							add(kindNATS, site.call.Pos(), fmt.Sprintf("exec.%s(%q)", fn.Name(), value), name, "")
						}
					}
				}
			}
			if isSynctestStart(fn) {
				index := 0
				if fn.Name() == "Test" {
					index = 1
				}
				if index < len(site.args) {
					var sig *types.Signature
					if t := site.paramType(index); t != nil {
						sig, _ = t.Underlying().(*types.Signature)
					}
					callback := site.callExpr()
					if index < len(site.argExprs) {
						callback = types.ExprString(site.argExprs[index])
					}
					*bubbles = append(*bubbles, bubbleStart{holder: holder, site: site, callback: site.args[index], expr: callback, callee: name, sig: sig, pos: site.call.Pos()})
				}
				continue
			}
		}
		for i, arg := range site.argExprs {
			for _, a := range s.onlyOf(site.args[i], funcs) {
				if a.kind == objFunc && isSynctestStart(a.fn) {
					to := outside
					if o.kind == objFunc {
						to = o.fn.FullName()
					}
					reason := fmt.Sprintf("passes testing/synctest.%s to %s, outside the repository, so the bubble it starts cannot be judged", a.fn.Name(), to)
					add(kindClockUnresolved, arg.Pos(), site.callExpr()+": "+reason, name, reason)
				}
			}
		}
	}
	if callsOutside || site.iface != nil {
		if taken := s.socketTaken(site, !callsOutside); taken != "" {
			var names []string
			if callsOutside {
				slices.Sort(outsideNames)
				names = slices.Compact(outsideNames)
			} else {
				names = []string{site.methodName()}
			}
			for _, name := range names {
				if !operating[name] {
					add(kindBubbleSocket, site.call.Pos(), fmt.Sprintf("%s takes a socket value: %s", expr, taken), name, "")
				}
			}
		}
	}
}

func (s *state) socketTaken(site *callSite, recvOnly bool) string {
	taken := &socketTally{alone: map[*object]bool{}, origins: map[string]bool{}}
	take := func(w pending) { s.tally(taken, w) }
	look := func(t types.Type, srcs []source) {
		if isNATS(t) {
			return
		}
		for _, src := range srcs {
			if src.obj != nil {
				take(pending{objects: []*object{src.obj}})
				continue
			}
			s.track.node(src.node)
			s.eachHeld(src.node, take)
		}
	}
	if site.hasRecv {
		look(site.recvType, site.recv)
	}
	for _, o := range s.siteCallees(site) {
		if o.recv != nil {
			look(o.recv.typ, []source{{node: o.recv}})
		}
	}
	if !recvOnly {
		for i, srcs := range site.args {
			look(site.argTypes[i], srcs)
		}
		for _, e := range site.argElems {
			if e != nil {
				look(e.typ, []source{{node: e}})
			}
		}
	}
	return taken.text()
}

func (s *state) socketOrigin(o *object) string {
	switch {
	case o.kind == objSocket:
		return o.why
	case o.kind == objConn && !s.inProcess(o):
		if origin, ok := s.p.connOrigins.Load(o); ok {
			return origin.(string)
		}
		at := s.p.fset.Position(o.site.call.Pos())
		origin, _ := s.p.connOrigins.LoadOrStore(o, fmt.Sprintf("the NATS connection made at %s:%d", at.Filename, at.Line))
		return origin.(string)
	}
	return ""
}
