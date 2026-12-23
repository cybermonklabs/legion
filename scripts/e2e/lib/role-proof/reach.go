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
)

// The kinds of evidence a test's reach holds. A kindBubbleSocket item is a call that takes a
// socket value, which is a socket operation only inside a bubble.
const (
	kindSocket = iota
	kindNATS
	kindSynctest
	kindClock
	kindUnresolved
	kindClockUnresolved
	kindBubbleSocket
)

// item is one piece of evidence: its kind, where it is, what it is, and the declaration whose
// body holds it; and, as the boundary and clock rows compare it with the base's, the call site it
// is an occurrence at, its callee (a resolved callee's full name, a marker's name, or an
// unresolved call's expression), the reason the runner gives for a call it cannot judge, whether
// one of the call's callees is a repository function whose body the walk cannot enter, and, for
// a call that does not resolve, the call, or the bubble start whose callback the walk cannot see.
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

func markCalled(called map[ast.Node]bool, fun ast.Expr) {
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		called[f] = true
	case *ast.SelectorExpr:
		called[f.Sel] = true
	case *ast.IndexExpr:
		markCalled(called, f.X)
	case *ast.IndexListExpr:
		markCalled(called, f.X)
	case *ast.FuncLit:
		called[f] = true
	}
}

// markerKind is the boundary a reference to a package-level name crosses, or -1.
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

// netSocketTypes are the types of package net whose values are sockets.
var netSocketTypes = []string{"Conn", "Listener", "PacketConn", "TCPConn", "UDPConn", "IPConn", "UnixConn", "TCPListener", "UnixListener"}

// socketOp names a function or method of the standard library that operates a socket, or "".
// The concrete conns of package net take their I/O methods from its unexported conn.
func socketOp(fn *types.Func) string {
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
	return funcLabel(fn)
}

// inProcess reports whether a nats.Connect call has an option argument that holds only values
// nats.InProcessServer made. Options.Connect never is.
func (s *state) inProcess(conn *object) bool {
	site := conn.site
	if !slices.ContainsFunc(site.callee, func(src source) bool { return src.obj != nil && isNATSFunc(src.obj.fn, "Connect") }) {
		return false
	}
	for i := 1; i < len(site.argExprs); i++ {
		objs := s.sourceObjects(site.args[i])
		if site.call.Ellipsis.IsValid() && i == len(site.argExprs)-1 && site.argElems[i] != nil {
			objs = s.objects(site.argElems[i])
		}
		if len(objs) > 0 && !slices.ContainsFunc(objs, func(o *object) bool { return o.kind != objMade || !isNATSFunc(o.fn, "InProcessServer") }) {
			return true
		}
	}
	return false
}

// onRealConnection reports whether NATS values belong to a connection nats.InProcessServer did
// not make, to one the walk cannot see, or are a socket value. A value of no connection, such as a
// message the test builds, is on none.
func (s *state) onRealConnection(srcs []source) bool {
	for _, o := range s.sourceObjects(srcs) {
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

// socketCall names the socket operation a call of a function outside the repository is, or "".
// Every method of the NATS client's packages on a connection that is not in-process is one.
func (s *state) socketCall(site *callSite, fn *types.Func) string {
	if label := socketOp(fn); label != "" {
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
	case recv != "":
		if site.recvExpr != nil && !s.onRealConnection(site.recv) {
			return ""
		}
	default:
		return ""
	}
	return funcLabel(fn)
}

func isNATSFunc(fn *types.Func, name string) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == natsPath && recvTypeName(fn) == "" && fn.Name() == name
}

// socketType names a socket type of a value passed to code outside the repository, or "".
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

// recvTypeName is the name of a method's receiver type, or "" for a function.
func recvTypeName(fn *types.Func) string {
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return ""
	}
	if named, ok := types.Unalias(derefType(recv.Type())).(*types.Named); ok {
		return named.Obj().Name()
	}
	return types.TypeString(recv.Type(), nil)
}

// funcLabel names a function as pkg.Name and a method as (pkg.Type).Name or (*pkg.Type).Name.
func funcLabel(fn *types.Func) string {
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

// withoutRecv is a signature as the type of its method value.
func withoutRecv(sig *types.Signature) *types.Signature {
	return types.NewSignatureType(nil, nil, nil, sig.Params(), sig.Results(), sig.Variadic())
}

// reached is what one test's reach holds: the helpers of its own directory, each kind of
// evidence, each as the inventory prints it, whether it starts a bubble, and, for each list of
// evidence the boundary and clock rows judge, each piece's keys.
type reached struct {
	helpers, nats, socket, synctest, clock     map[string]bool
	bubbleSocket, unresolved, bubbleUnresolved map[string]bool
	bubbles                                    bool
	ev                                         map[string]map[string]*evidenceOf
}

// evidenceKey is a piece of evidence of a test as the rows compare it with the base's, with no
// position in it: whether the test's own reach holds it, which keys it by the test and otherwise
// by the test binary; the function that holds it, qualified by its package; for the clock row,
// the bubble that reaches it, its holder and callee; the callee; and the reason for a call the
// runner cannot judge.
type evidenceKey struct {
	own                    bool
	holder, bubble, callee string
	reason                 string
}

// evidenceOf is one printed piece of evidence: its occurrences under each of its keys, and why it
// fails whatever the base holds, where it does. A clock occurrence is a bubble start and a call
// site; any other, a call site.
type evidenceOf struct {
	keys   map[evidenceKey]map[string]bool
	always string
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

// unresolvedCall is a call that does not resolve: why, as its evidence prints it, the reasons it
// is keyed by, one for each distinct reason with its positions taken out, and whether one of its
// callees is a repository function whose body the walk cannot enter.
type unresolvedCall struct {
	site    *callSite
	why     string
	reasons []string
	defect  bool
}

// bodyRead is what one body contributes to the evidence of every reach that holds it: its items,
// the bubbles it starts and its calls that do not resolve.
type bodyRead struct {
	items      []heldItem
	bubbles    []bubbleStart
	unresolved []unresolvedCall
}

// bubbleRead is what one bubble contributes: the items its callback gives, the socket operations
// its callback is itself, and the bodies that run in it.
type bubbleRead struct {
	items   []heldItem
	sockets []heldItem
	in      []*funcNode
}

// bubbleRef is a bubble as a key names it, its holder and callee, and where it starts.
type bubbleRef struct {
	name  string
	start token.Pos
}

// helper is how a body of a test's own directory is listed among its helpers.
type helper struct {
	label, dir string
}

// reader reads the evidence of reaches from one solved state, reading each body and each bubble
// once however many reaches hold it. A binary's reader reads the calls that may start a bubble
// the walk cannot see from the binary's signatures in sigs; a test's own reader from the
// functions its reach uses as values. bin is the test binary a test's own reader, or the reader of
// the binary's seed, reads within.
type reader struct {
	s       *state
	binary  bool
	bin     *binary
	sigs    []bubbleSig
	bodies  map[*funcNode]*bodyRead
	bubbles map[*callSite]*bubbleRead
	helpers map[*funcNode]helper
}

func newReader(s *state) *reader {
	return &reader{s: s, bodies: map[*funcNode]*bodyRead{}, bubbles: map[*callSite]*bubbleRead{}, helpers: map[*funcNode]helper{}}
}

func (r *reader) body(fn *funcNode) *bodyRead {
	if read := r.bodies[fn]; read != nil {
		return read
	}
	read := &bodyRead{}
	t := r.s.p.template(fn)
	for _, it := range t.items {
		read.items = append(read.items, heldItem{it, fn})
	}
	for _, site := range t.calls {
		r.s.classify(site, &read.items, &read.bubbles, &read.unresolved)
	}
	r.bodies[fn] = read
	return read
}

func (r *reader) helper(fn *funcNode) helper {
	if h, ok := r.helpers[fn]; ok {
		return h
	}
	at := r.s.p.fset.Position(fn.decl.Pos())
	h := helper{label: fmt.Sprintf("%s (%s:%d)", funcKey(fn.decl), at.Filename, at.Line), dir: path.Dir(at.Filename)}
	r.helpers[fn] = h
	return h
}

// bubble reads one bubble: its callback's values, and each body the call graph reaches from the
// bodies among them.
func (r *reader) bubble(b bubbleStart) *bubbleRead {
	if read := r.bubbles[b.site]; read != nil {
		return read
	}
	s := r.s
	read := &bubbleRead{}
	in := b.holder.holder()
	objs := s.sourceObjects(b.callback)
	if len(objs) == 0 {
		reason := "its callback holds no value the walk can see"
		read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: types.ExprString(b.site.call) + ": " + reason, in: in, site: b.pos, callee: b.expr, reason: reason, call: b.site, callback: true}, b.holder})
	}
	queue := s.callbackCandidates(b.site)
	var unseen []string
	for _, o := range objs {
		switch o.kind {
		case objLit:
			queue = append(queue, o.lit)
		case objFunc:
			if body := s.p.decls[o.fn]; body != nil {
				queue = append(queue, body)
			} else if label := socketOp(o.fn); label != "" {
				it := item{kind: kindSocket, pos: b.pos, text: label, in: in, site: b.pos, callee: o.fn.FullName()}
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
		text := types.ExprString(b.site.call) + ": " + cannotSee + unseen[0]
		for _, why := range reasonKeys(unseen) {
			read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: text, in: in, site: b.pos, callee: b.expr, reason: cannotSee + why, call: b.site, callback: true}, b.holder})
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
	r.bubbles[b.site] = read
	return read
}

// holderName names the function that holds a body, qualified by its package's import path, and a
// package's initializers as its initializers.
func holderName(fn *funcNode) string {
	pkg, _, _ := strings.Cut(fn.pkg.id, " ")
	if decl := fn.holder(); decl != nil {
		return pkg + "." + funcKey(decl)
	}
	return pkg + ": the package-level variable initializers"
}

// positions are the positions a reason or a literal's name holds: " (file:line)", " at
// file:line", and a line and column after a Go file's name.
var positions = []*regexp.Regexp{
	regexp.MustCompile(` \([^()]*\.go:[0-9]+(:[0-9]+)?\)`),
	regexp.MustCompile(` at [^ ;,()]*\.go:[0-9]+(:[0-9]+)?`),
	regexp.MustCompile(`\.go:[0-9]+(:[0-9]+)?`),
}

// noPositions is text with each position taken out.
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

// reasonKeys are the distinct reasons of a call's whys, each with its positions taken out, sorted:
// a call is keyed once by each, so a reason that joins a call adds a key and changes no other.
func reasonKeys(whys []string) []string {
	keys := make([]string, 0, len(whys))
	for _, why := range whys {
		keys = append(keys, noPositions(why))
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// reachOf reads a test's evidence from the bodies its reach holds, or with no test the evidence
// of the bodies every test of the binary runs with. A bubble's callback starts the clock
// question: the bodies reachable from it in the call graph run in the bubble.
func (r *reader) reachOf(test *funcNode, bodies []*funcNode) reached {
	s := r.s
	found := reached{
		helpers: map[string]bool{}, nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{},
		bubbleSocket: map[string]bool{}, unresolved: map[string]bool{}, bubbleUnresolved: map[string]bool{},
		ev: map[string]map[string]*evidenceOf{"real_nats": {}, "unresolved": {}, "synctest_socket": {}, "synctest_unresolved": {}},
	}
	fset := s.p.fset
	testDir := ""
	if test != nil {
		testDir = path.Dir(fset.Position(test.decl.Pos()).Filename)
	}
	var items []heldItem
	var bubbles []bubbleStart
	var unresolved []unresolvedCall
	var uses []*funcNode
	var starts []*types.Func
	for _, fn := range bodies {
		if test != nil && fn.decl != nil && fn.decl != test.decl {
			if h := r.helper(fn); h.dir == testDir {
				found.helpers[h.label] = true
			}
		}
		if !r.binary {
			t := s.p.template(fn)
			uses = append(uses, t.uses...)
			starts = append(starts, t.starts...)
		}
		read := r.body(fn)
		items = append(items, read.items...)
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
				items = append(items, h)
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
	// seed is the binary's reach, its TestMain and initializers, in a test's own fixpoint: a piece
	// outside the test-body reach is keyed by the binary where the seed holds it, and by the test
	// otherwise.
	seed := s
	for seed.parent != nil {
		seed = seed.parent
	}
	keyedByTest := func(holder *funcNode) bool {
		return own[holder] || (seed != s && !seed.reached(holder))
	}
	for _, u := range unresolved {
		if inBubble[u.site.holder] != nil {
			continue
		}
		c := ""
		switch {
		case r.binary:
			c = hiddenBySig(r.sigs, u.site)
		case seed == s || keyedByTest(u.site.holder):
			c = s.hiddenBubble(u.site, uses, starts)
		default:
			// A binary-keyed finding takes its candidates from the binary's TestMain and
			// initializers alone, as the base pass counts it.
			c = r.bin.seedHiddenBubble(u.site)
		}
		if c != "" {
			const hides = "%s; %s, a function used as a value with this call's signature, reaches testing/synctest's Test or Run, so the call may start a bubble the walk cannot see"
			text := types.ExprString(u.site.call) + ": " + fmt.Sprintf(hides, u.why, c)
			for _, why := range u.reasons {
				items = append(items, heldItem{item{kind: kindClockUnresolved, pos: u.site.call.Pos(), text: text, in: u.site.holder.holder(), site: u.site.call.Pos(), callee: types.ExprString(u.site.call.Fun), reason: fmt.Sprintf(hides, why, c), defect: u.defect, call: u.site}, u.site.holder})
			}
		}
	}
	record := func(list, text string, it item, holder *funcNode, bubbles []bubbleRef) {
		e := found.ev[list][text]
		if e == nil {
			e = &evidenceOf{keys: map[evidenceKey]map[string]bool{}}
			found.ev[list][text] = e
		}
		byTest := keyedByTest(holder)
		if e.always == "" {
			if it.defect {
				e.always = "a runner defect: a repository function whose body the walk cannot enter"
			} else if byTest {
				e.always = r.countedTarget(it, s)
			} else {
				e.always = r.countedTarget(it, seed)
			}
		}
		site := it.site
		if !site.IsValid() {
			site = it.pos
		}
		at := fset.Position(site).String()
		key := evidenceKey{own: byTest, holder: holderName(holder), callee: noPositions(it.callee), reason: noPositions(it.reason)}
		if bubbles == nil {
			if e.keys[key] == nil {
				e.keys[key] = map[string]bool{}
			}
			e.keys[key][at] = true
			return
		}
		for _, b := range bubbles {
			key.bubble = b.name
			if e.keys[key] == nil {
				e.keys[key] = map[string]bool{}
			}
			e.keys[key][fset.Position(b.start).String()+" "+at] = true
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
	for _, h := range items {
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
	return found
}

// countedTarget names code the range adds or alters that assigns a value to the place a call that
// does not resolve reads the value it calls through, or passes a value as an argument to a
// repository parameter that flows to that place, or is "". The code is the finding's own
// fixpoint st's, and for a place of shared package state also the binary's fixpoint's, since
// another test or TestMain can leave a value there. The place is any target of a pointer of the
// type a value is read through, and otherwise the variable, field or element whose address is
// taken. An address-taken variable, field or element is a target of a pointer of its type, so a
// write through such a pointer is a write to it too, and a write to it is a write to every target
// of such a pointer. st is the test's own fixpoint for a test-keyed finding and the binary's
// TestMain and initializer reach for a binary-keyed one.
func (r *reader) countedTarget(it item, st *state) string {
	if it.call == nil {
		return ""
	}
	var lost []*object
	switch {
	case it.callback:
		if i := callbackIndex(st, it.call); i >= 0 {
			lost = st.sourceObjects(it.call.args[i])
		}
	case it.call.iface != nil:
		lost = append(st.sourceObjects(it.call.recv), st.siteCallees(it.call)...)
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
	why := writesTo(st, places)
	if r.bin != nil && r.bin.state != st {
		if shared := r.bin.sharedPlaces(places); len(shared) > 0 {
			why = append(why, writesTo(r.bin.state, shared)...)
		}
	}
	if len(why) == 0 {
		return ""
	}
	slices.Sort(why)
	return why[0]
}

// writesTo describes each write to one of places by code the range adds or alters that st holds:
// an assignment, or an argument passed to a repository parameter that flows there.
func writesTo(st *state, places map[place]bool) []string {
	p := st.p
	var why []string
	for _, a := range p.altered {
		if !st.reached(a) {
			continue
		}
		t := p.template(a)
		for _, pl := range writtenPlaces(st, t, nil) {
			if places[pl] {
				why = append(why, fmt.Sprintf("%s assigns a value to %s, where the call reads the value it calls through", noPositions(a.describe(p.fset)), noPositions(p.placeText(pl))))
			}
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
				if f == nil || f.sig == nil {
					continue
				}
				params := f.sig.Params()
				for i := range params.Len() {
					pn := p.varNodeOf(params.At(i).Origin())
					if pn == nil || i >= len(site.args) || len(site.args[i]) == 0 {
						continue
					}
					for _, pl := range writtenPlaces(st, p.template(f), pn) {
						if places[pl] {
							why = append(why, fmt.Sprintf("%s passes a value to %s's parameter %s, which flows to %s, where the call reads the value it calls through", noPositions(a.describe(p.fset)), noPositions(f.describe(p.fset)), params.At(i).Name(), noPositions(p.placeText(pl))))
						}
					}
				}
			}
		}
	}
	return why
}

// writtenPlaces lists the places a body's template writes in st's binary: every place it writes,
// or with from set, the places it writes a value of from to, directly or through the locations
// from flows to in two steps. A read of a variable or field whose address no package the binary
// links takes is that variable's or field's own location here.
func writtenPlaces(st *state, t *template, from *node) []place {
	own := map[*node]*node{}
	for _, r := range t.unseen {
		if r.v != nil && !st.bin.taken.vars[r.v] {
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
	for _, f := range t.flows {
		if holds([]source{f.from}) {
			out = append(out, st.placesOf(f.to)...)
		}
	}
	return out
}

// callbackIndex is the index of the callback argument of a call that starts a bubble, or -1.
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

// where prints one piece of evidence, naming the declaration that holds it unless it is the
// test's own.
func (s *state) where(it item, test *funcNode) string {
	at := s.p.fset.Position(it.pos)
	text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, it.text)
	if it.in != nil && (test == nil || it.in != test.decl) {
		text += " in " + funcKey(it.in)
	}
	return text
}

// calleeSig is the signature of a call's callee as the type of a function value, or nil.
func calleeSig(site *callSite) *types.Signature {
	callee := site.holder.pkg.info.TypeOf(site.call.Fun) // a call's callee is one value, never a tuple
	if callee == nil {
		return nil
	}
	sig, ok := callee.Underlying().(*types.Signature)
	if !ok {
		return nil
	}
	return withoutRecv(sig)
}

// hiddenBubble names a function the reach uses as a value, of the signature of a call that does
// not resolve, that may start a synctest bubble: testing/synctest's Test or Run itself, or a
// repository function that reaches one of them. It is "" where there is none.
func (s *state) hiddenBubble(site *callSite, uses []*funcNode, starts []*types.Func) string {
	sig := calleeSig(site)
	if sig == nil {
		return ""
	}
	for _, start := range starts {
		if types.Identical(start.Type(), sig) {
			return "testing/synctest." + start.Name()
		}
	}
	var found *funcNode
	for _, use := range uses {
		if use.sig == nil || !types.Identical(withoutRecv(use.sig), sig) || !s.startsBubble(use) {
			continue
		}
		if found == nil || use.id < found.id {
			found = use
		}
	}
	if found == nil {
		return ""
	}
	return found.name(s.p.fset)
}

// startsBubble reports whether a body reaches testing/synctest's Test or Run: by a call of one,
// or by naming one as a value, in itself or in a body it reaches through its direct calls, the
// function values it names, and the calls the test's fixpoint resolved. A search that finds none
// has walked all a body reaches, so no body it saw reaches one either; and a body that reaches an
// answered body has that body's answer among its own, so a search stops there. The state is
// settled before its evidence is read, so each answer holds for the state's life.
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
			push(use)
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

// classify reads one call of the reach: a callee the walk cannot see, an interface value whose
// dynamic type it cannot see, a call that reaches no callee at all, a socket operation, a method of
// an interface the repository declares called on a NATS value of a real connection, a socket
// handed to code outside the repository, a call that takes a socket value, a natsd process, a
// synctest bubble, and synctest's own start handed to code outside. A call is keyed once by each
// distinct reason, and by each callee, so no key of it changes when another reason or callee
// joins it.
func (s *state) classify(site *callSite, items *[]heldItem, bubbles *[]bubbleStart, unresolved *[]unresolvedCall) {
	holder := site.holder
	info := holder.pkg.info
	in := holder.holder()
	expr := types.ExprString(site.call.Fun)
	operates := false
	add := func(kind int, pos token.Pos, text, callee, reason string) {
		*items = append(*items, heldItem{item{kind: kind, pos: pos, text: text, in: in, site: site.call.Pos(), callee: callee, reason: reason}, holder})
		operates = operates || kind == kindSocket
	}
	// nameOf is the name a callee is keyed by: a function's full name, a value code outside the
	// repository made by its maker, and otherwise the call's expression.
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
			unseen = append(unseen, o.fn.FullName()+", a repository function whose body the walk cannot enter")
			defect = true
		}
		if origin := s.socketOrigin(o); origin != "" {
			add(kindBubbleSocket, site.call.Pos(), fmt.Sprintf("%s takes a socket value: %s", expr, origin), expr, "")
		}
	}
	if site.iface != nil && s.p.repoInterface(site.iface) {
		onNATS := false
		for _, o := range s.sourceObjects(site.recv) {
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
			add(kindSocket, site.call.Pos(), funcLabel(site.method)+" on a NATS value of a connection that is not in-process", site.method.FullName(), "")
		}
	}
	// A call reaches no callee only through a function value or an interface the repository
	// declares, where the walk sees no value: every other call has its function or method. The
	// candidates a state that walks them takes for such a call leave it one that does not resolve.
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
		if len(unseen) > 1 {
			why += fmt.Sprintf(" (and %d more)", len(slices.Compact(unseen))-1)
		}
		text := types.ExprString(site.call) + ": " + why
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
			outside = funcLabel(o.fn)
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
			if label := s.socketCall(site, fn); label != "" {
				add(kindSocket, site.call.Pos(), label, name, "")
			}
			if fn.Pkg() != nil && fn.Pkg().Path() == "os/exec" && recvTypeName(fn) == "" && (fn.Name() == "Command" || fn.Name() == "CommandContext") {
				for _, arg := range site.argExprs {
					if tv := info.Types[arg]; tv.Value != nil && tv.Value.Kind() == constant.String { // a constant is never a tuple
						if value := constant.StringVal(tv.Value); path.Base(value) == "natsd" || path.Base(value) == "nats-server" {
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
					callback := types.ExprString(site.call)
					if index < len(site.argExprs) {
						callback = types.ExprString(site.argExprs[index])
					}
					*bubbles = append(*bubbles, bubbleStart{holder: holder, site: site, callback: site.args[index], expr: callback, callee: name, sig: sig, pos: site.call.Pos()})
				}
				continue
			}
		}
		for i, arg := range site.argExprs {
			for _, a := range s.sourceObjects(site.args[i]) {
				if a.kind == objFunc && isSynctestStart(a.fn) {
					to := outside
					if o.kind == objFunc {
						to = o.fn.FullName()
					}
					reason := fmt.Sprintf("passes testing/synctest.%s to %s, outside the repository, so the bubble it starts cannot be judged", a.fn.Name(), to)
					add(kindClockUnresolved, arg.Pos(), types.ExprString(site.call)+": "+reason, name, reason)
				}
			}
		}
	}
	if !operates && (callsOutside || site.iface != nil) {
		if taken := s.socketTaken(site, !callsOutside); taken != "" {
			var names []string
			if callsOutside {
				slices.Sort(outsideNames)
				names = slices.Compact(outsideNames)
			} else {
				names = []string{site.method.FullName()}
			}
			for _, name := range names {
				add(kindBubbleSocket, site.call.Pos(), fmt.Sprintf("%s takes a socket value: %s", expr, taken), name, "")
			}
		}
	}
}

// socketTaken names the socket value a call takes as its receiver or, unless recvOnly, an
// argument, or "": a socket value, or a NATS connection that is not in-process, held by a value of
// a type that is not one of the NATS client's, which the NATS rules judge.
func (s *state) socketTaken(site *callSite, recvOnly bool) string {
	var origins []string
	look := func(t types.Type, srcs []source) {
		if isNATS(t) {
			return
		}
		for _, o := range s.sourceObjects(srcs) {
			if origin := s.socketOrigin(o); origin != "" {
				origins = append(origins, origin)
			}
		}
	}
	if site.recvExpr != nil {
		look(site.recvType, site.recv)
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
	if len(origins) == 0 {
		return ""
	}
	slices.Sort(origins)
	origins = slices.Compact(origins)
	taken := origins[0]
	if len(origins) > 1 {
		taken += fmt.Sprintf(" (and %d more)", len(origins)-1)
	}
	return taken
}

// socketOrigin names where a socket value comes from, or a NATS connection that is not
// in-process, and is "" for any other value.
func (s *state) socketOrigin(o *object) string {
	switch {
	case o.kind == objSocket:
		return o.why
	case o.kind == objConn && !s.inProcess(o):
		at := s.p.fset.Position(o.site.call.Pos())
		return fmt.Sprintf("the NATS connection made at %s:%d", at.Filename, at.Line)
	}
	return ""
}
