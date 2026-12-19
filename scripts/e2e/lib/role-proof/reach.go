//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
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
// body holds it.
type item struct {
	kind int
	pos  token.Pos
	text string
	in   *ast.FuncDecl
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

// reached is what one test's reach holds: the helpers of its own directory, the changed functions
// among them, each kind of evidence, each as the inventory prints it, and whether it starts a
// bubble.
type reached struct {
	helpers, touched, nats, socket, synctest, clock map[string]bool
	bubbleSocket, unresolved, bubbleUnresolved      map[string]bool
	bubbles                                         bool
}

type heldItem struct {
	it     item
	holder *funcNode
}

type bubbleStart struct {
	holder   *funcNode
	site     *callSite
	callback []source
	pos      token.Pos
}

type unresolvedCall struct {
	site *callSite
	why  string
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
	sockets []item
	in      []*funcNode
}

// helper is how a body of a test's own directory is listed among its helpers.
type helper struct {
	label, dir, key string
}

// reader reads the evidence of reaches from one solved state, reading each body and each bubble
// once however many reaches hold it. A binary's reader reads the calls that may start a bubble
// the walk cannot see from the binary's signatures in sigs; a test's own reader from the
// functions its reach uses as values.
type reader struct {
	s       *state
	binary  bool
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
	key := funcKey(fn.decl)
	h := helper{label: fmt.Sprintf("%s (%s:%d)", key, at.Filename, at.Line), dir: path.Dir(at.Filename), key: key}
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
		read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: types.ExprString(b.site.call) + ": its callback holds no value the walk can see", in: in}, b.holder})
	}
	var queue []*funcNode
	var unseen []string
	for _, o := range objs {
		switch o.kind {
		case objLit:
			queue = append(queue, o.lit)
		case objFunc:
			if body := s.p.decls[o.fn]; body != nil {
				queue = append(queue, body)
			} else if label := socketOp(o.fn); label != "" {
				read.items = append(read.items, heldItem{item{kind: kindSocket, pos: b.pos, text: label, in: in}, nil})
				read.sockets = append(read.sockets, item{pos: b.pos, text: label, in: in})
			}
		case objUnknown:
			unseen = append(unseen, o.why)
		case objMade:
			unseen = append(unseen, "a value code outside the repository made")
		}
	}
	if len(unseen) > 0 {
		slices.Sort(unseen)
		read.items = append(read.items, heldItem{item{kind: kindClockUnresolved, pos: b.pos, text: fmt.Sprintf("%s: its callback is a value the walk cannot see, so it cannot see what runs in the bubble: %s", types.ExprString(b.site.call), unseen[0]), in: in}, b.holder})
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

// reachOf reads a test's evidence from the bodies its reach holds. A bubble's callback starts the
// clock question: the bodies reachable from it in the call graph run in the bubble.
func (r *reader) reachOf(test *funcNode, bodies []*funcNode, changed map[string]string) reached {
	s := r.s
	found := reached{
		helpers: map[string]bool{}, touched: map[string]bool{}, nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{},
		bubbleSocket: map[string]bool{}, unresolved: map[string]bool{}, bubbleUnresolved: map[string]bool{},
	}
	fset := s.p.fset
	testDir := path.Dir(fset.Position(test.decl.Pos()).Filename)
	var items []heldItem
	var bubbles []bubbleStart
	var unresolved []unresolvedCall
	var uses []*funcNode
	var starts []*types.Func
	for _, fn := range bodies {
		if fn.decl != nil && fn.decl != test.decl {
			if h := r.helper(fn); h.dir == testDir {
				found.helpers[h.label] = true
				if _, ok := changed[h.key]; ok {
					found.touched[h.key] = true
				}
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
	inBubble := map[*funcNode]bool{}
	for _, b := range bubbles {
		read := r.bubble(b)
		items = append(items, read.items...)
		for _, it := range read.sockets {
			found.bubbleSocket[s.where(it, test)] = true
		}
		for _, fn := range read.in {
			inBubble[fn] = true
		}
	}
	for _, u := range unresolved {
		if inBubble[u.site.holder] {
			continue
		}
		c := ""
		if r.binary {
			c = hiddenBySig(r.sigs, u.site)
		} else {
			c = s.hiddenBubble(u.site, uses, starts)
		}
		if c != "" {
			items = append(items, heldItem{item{kind: kindClockUnresolved, pos: u.site.call.Pos(), text: fmt.Sprintf("%s: %s; %s, a function used as a value with this call's signature, reaches testing/synctest's Test or Run, so the call may start a bubble the walk cannot see", types.ExprString(u.site.call), u.why, c), in: u.site.holder.holder()}, u.site.holder})
		}
	}
	for _, h := range items {
		bubble := h.holder != nil && inBubble[h.holder]
		switch h.it.kind {
		case kindSocket:
			found.socket[s.where(h.it, test)] = true
			if bubble {
				found.bubbleSocket[s.where(h.it, test)] = true
			}
		case kindBubbleSocket:
			if bubble {
				found.socket[s.where(h.it, test)] = true
				found.bubbleSocket[s.where(h.it, test)] = true
			}
		case kindNATS:
			found.nats[s.where(h.it, test)] = true
		case kindSynctest:
			found.synctest[s.where(h.it, test)] = true
		case kindClock:
			found.clock[s.where(h.it, test)] = true
		case kindUnresolved:
			at := fset.Position(h.it.pos)
			text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, h.it.text)
			found.unresolved[text] = true
			if bubble {
				found.bubbleUnresolved[text] = true
			}
		case kindClockUnresolved:
			at := fset.Position(h.it.pos)
			found.bubbleUnresolved[fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, h.it.text)] = true
		}
	}
	return found
}

// where prints one piece of evidence, naming the declaration that holds it unless it is the
// test's own.
func (s *state) where(it item, test *funcNode) string {
	at := s.p.fset.Position(it.pos)
	text := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, it.text)
	if it.in != nil && it.in != test.decl {
		text += " in " + funcKey(it.in)
	}
	return text
}

// calleeSig is the signature of a call's callee as the type of a function value, or nil.
func calleeSig(site *callSite) *types.Signature {
	callee := site.holder.pkg.info.TypeOf(site.call.Fun)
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
	return found.describe(s.p.fset)
}

// startsBubble reports whether a body reaches testing/synctest's Test or Run: by a call of one,
// or by naming one as a value, in itself or in a body it reaches through its direct calls, the
// function values it names, and the calls the test's fixpoint resolved.
func (s *state) startsBubble(n *funcNode) bool {
	if found, ok := s.startsMemo[n]; ok {
		return found
	}
	seen := map[*funcNode]bool{n: true}
	queue := []*funcNode{n}
	found := false
	visit := func(o *object) {
		var next *funcNode
		switch {
		case o.kind == objFunc && isSynctestStart(o.fn):
			found = true
		case o.kind == objFunc:
			next = s.p.decls[o.fn]
		case o.kind == objLit:
			next = o.lit
		}
		if next != nil && !seen[next] {
			seen[next] = true
			queue = append(queue, next)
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
			if !seen[use] {
				seen[use] = true
				queue = append(queue, use)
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
		for _, next := range s.successors(fn) {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	s.startsMemo[n] = found
	return found
}

// classify reads one call of the reach: a callee the walk cannot see, an interface value whose
// dynamic type it cannot see, a socket operation, a method of an interface the repository
// declares called on a NATS value of a real connection, a socket handed to code outside the
// repository, a call that takes a socket value, a natsd process, a synctest bubble, and synctest's
// own start handed to code outside.
func (s *state) classify(site *callSite, items *[]heldItem, bubbles *[]bubbleStart, unresolved *[]unresolvedCall) {
	holder := site.holder
	info := holder.pkg.info
	in := holder.holder()
	operates := false
	add := func(kind int, pos token.Pos, text string) {
		*items = append(*items, heldItem{item{kind: kind, pos: pos, text: text, in: in}, holder})
		operates = operates || kind == kindSocket
	}
	callees := s.siteCallees(site)
	var unseen []string
	for _, o := range callees {
		switch {
		case o.kind == objUnknown:
			unseen = append(unseen, o.why)
		case o.kind == objFunc && s.p.decls[o.fn] == nil && s.p.inRepo(o.fn.Pkg()):
			unseen = append(unseen, funcLabel(o.fn)+", a repository function whose body the walk cannot enter")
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
			add(kindSocket, site.call.Pos(), funcLabel(site.method)+" on a NATS value of a connection that is not in-process")
		}
	}
	if len(unseen) > 0 {
		slices.Sort(unseen)
		why := unseen[0]
		if len(unseen) > 1 {
			why += fmt.Sprintf(" (and %d more)", len(slices.Compact(unseen))-1)
		}
		add(kindUnresolved, site.call.Pos(), types.ExprString(site.call)+": "+why)
		*unresolved = append(*unresolved, unresolvedCall{site, why})
	}
	callsOutside := false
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
		for i, arg := range site.argExprs {
			t := info.TypeOf(arg)
			name := socketType(t)
			if name == "" || (isNATSConn(t) && !s.onRealConnection(site.args[i])) {
				continue
			}
			add(kindSocket, arg.Pos(), fmt.Sprintf("passes a %s to %s", name, outside))
		}
		if o.kind == objFunc {
			fn := o.fn
			if label := s.socketCall(site, fn); label != "" {
				add(kindSocket, site.call.Pos(), label)
			}
			if fn.Pkg() != nil && fn.Pkg().Path() == "os/exec" && recvTypeName(fn) == "" && (fn.Name() == "Command" || fn.Name() == "CommandContext") {
				for _, arg := range site.argExprs {
					if tv := info.Types[arg]; tv.Value != nil && tv.Value.Kind() == constant.String {
						if value := constant.StringVal(tv.Value); path.Base(value) == "natsd" || path.Base(value) == "nats-server" {
							add(kindNATS, site.call.Pos(), fmt.Sprintf("exec.%s(%q)", fn.Name(), value))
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
					*bubbles = append(*bubbles, bubbleStart{holder: holder, site: site, callback: site.args[index], pos: site.call.Pos()})
				}
				continue
			}
		}
		for i, arg := range site.argExprs {
			for _, a := range s.sourceObjects(site.args[i]) {
				if a.kind == objFunc && isSynctestStart(a.fn) {
					add(kindClockUnresolved, arg.Pos(), fmt.Sprintf("%s: passes testing/synctest.%s to %s, outside the repository, so the bubble it starts cannot be judged", types.ExprString(site.call), a.fn.Name(), outside))
				}
			}
		}
	}
	if !operates && (callsOutside || site.iface != nil) {
		if taken := s.socketTaken(site, !callsOutside); taken != "" {
			add(kindBubbleSocket, site.call.Pos(), fmt.Sprintf("%s takes a socket value: %s", types.ExprString(site.call.Fun), taken))
		}
	}
}

// socketTaken names the socket value a call takes as its receiver or, unless recvOnly, an
// argument, or "": a socket value, or a NATS connection that is not in-process, held by a value of
// a type that is not one of the NATS client's, which the NATS rules judge.
func (s *state) socketTaken(site *callSite, recvOnly bool) string {
	info := site.holder.pkg.info
	var origins []string
	look := func(t types.Type, srcs []source) {
		if isNATS(t) {
			return
		}
		for _, o := range s.sourceObjects(srcs) {
			switch {
			case o.kind == objSocket:
				origins = append(origins, o.why)
			case o.kind == objConn && !s.inProcess(o):
				at := s.p.fset.Position(o.site.call.Pos())
				origins = append(origins, fmt.Sprintf("the NATS connection made at %s:%d", at.Filename, at.Line))
			}
		}
	}
	if site.recvExpr != nil {
		look(info.TypeOf(site.recvExpr), site.recv)
	}
	if !recvOnly {
		if site.tuple != nil {
			if tuple, ok := info.TypeOf(site.argExprs[0]).(*types.Tuple); ok {
				for i, srcs := range site.tuple {
					look(tuple.At(i).Type(), srcs)
				}
			}
		} else {
			for i, srcs := range site.args {
				look(info.TypeOf(site.argExprs[i]), srcs)
			}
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
