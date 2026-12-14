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

// The kinds of evidence a walk records.
const (
	kindSocket = iota
	kindNATS
	kindSynctest
	kindClock
	kindUnresolved
	kindHidden
	kindClockUnresolved
)

// item is one piece of evidence: its kind, where it is, what it is, and the declaration whose
// body holds it.
type item struct {
	kind int
	pos  token.Pos
	text string
	in   *ast.FuncDecl
}

type walkKey struct {
	node   *funcNode
	env    *env
	bubble bool
}

// walkNode is one body walked in one context: the evidence of its own code, and the walks of the
// bodies it reaches. A walk met again while it runs links to the same node, so the walks form a
// graph and each test's evidence is the union over what its walk reaches.
type walkNode struct {
	fn       *funcNode
	bubble   bool
	items    []item
	seen     map[item]bool
	children []*walkNode
}

func (wn *walkNode) add(it item) {
	if !wn.seen[it] {
		wn.seen[it] = true
		wn.items = append(wn.items, it)
	}
}

// walk walks a body once for each context: the bindings of its parameters, the context a
// literal was made in, and whether it runs in a synctest bubble.
func (w *walker) walk(n *funcNode, en *env, bubble bool) *walkNode {
	key := walkKey{n, en, bubble}
	if wn := w.walks[key]; wn != nil {
		return wn
	}
	wn := &walkNode{fn: n, bubble: bubble, seen: map[item]bool{}}
	w.walks[key] = wn
	if n.body == nil {
		return wn
	}
	w.onStack[n]++
	defer func() { w.onStack[n]-- }()
	info := n.pkg.info
	called := map[ast.Node]bool{}
	ast.Inspect(n.body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			// A literal runs in the context of the body that holds it, with what its own
			// parameters are bound to supplied by whoever calls it; a call that resolves to it
			// walks it again with that call's bindings.
			if lit := w.lits[litKey{n.pkg, x}]; lit != nil && !called[x] {
				w.enter(wn, x.Pos(), "a function literal", lit, w.intern(lit, nil, en, true), bubble)
			}
			return false
		case *ast.CallExpr:
			markCalled(called, x.Fun)
			w.call(wn, en, x)
		case *ast.Ident:
			w.reference(wn, x, called[x])
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i := range x.Lhs {
					w.convert(wn, x.Rhs[i], info.TypeOf(x.Lhs[i]))
				}
			}
		case *ast.ValueSpec:
			if x.Type != nil && len(x.Values) == len(x.Names) {
				for i, name := range x.Names {
					if obj := info.Defs[name]; obj != nil {
						w.convert(wn, x.Values[i], obj.Type())
					}
				}
			}
		case *ast.ReturnStmt:
			if n.sig != nil && len(x.Results) == n.sig.Results().Len() {
				for i, result := range x.Results {
					w.convert(wn, result, n.sig.Results().At(i).Type())
				}
			}
		case *ast.CompositeLit:
			w.literalConversions(wn, x)
		case *ast.SendStmt:
			if ch, ok := derefType(info.TypeOf(x.Chan)).Underlying().(*types.Chan); ok {
				w.convert(wn, x.Value, ch.Elem())
			}
		}
		return true
	})
	return wn
}

// enter links a walk of a body into wn, unless the body is already on the walk's stack in so
// many other contexts that its bindings grow without end.
func (w *walker) enter(wn *walkNode, pos token.Pos, what string, n *funcNode, en *env, bubble bool) {
	if _, walked := w.walks[walkKey{n, en, bubble}]; !walked && w.onStack[n] >= maxReentry {
		w.unresolved(wn, nil, pos, what, fmt.Sprintf("it reaches %s again through new function values, deeper than the walk follows", describeNode(n)))
		return
	}
	wn.children = append(wn.children, w.walk(n, en, bubble))
}

func describeNode(n *funcNode) string {
	if n.decl != nil {
		return funcKey(n.decl)
	}
	return "a function literal"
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

// reference records the boundary markers a name refers to, and walks a repository function or
// method that is referred to and not called, since anything may call it.
func (w *walker) reference(wn *walkNode, id *ast.Ident, isCalled bool) {
	obj := wn.fn.pkg.info.Uses[id]
	if obj == nil {
		return
	}
	if kind := markerKind(obj); kind >= 0 {
		wn.add(item{kind: kind, pos: id.Pos(), text: obj.Pkg().Name() + "." + obj.Name(), in: wn.fn.holder()})
	}
	fn, ok := obj.(*types.Func)
	if !ok || isCalled {
		return
	}
	recv := fn.Type().(*types.Signature).Recv()
	for _, v := range w.methodValues(fn, recv != nil && types.IsInterface(recv.Type())).vals {
		if node := w.decls[v.fn]; node != nil {
			w.enter(wn, id.Pos(), id.Name, node, w.intern(node, nil, nil, true), wn.bubble)
		}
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

// call resolves a call and walks what it reaches: a repository function or literal with its
// parameters bound to the call's arguments, and a function outside the repository by what it is.
func (w *walker) call(wn *walkNode, en *env, call *ast.CallExpr) {
	p := wn.fn.pkg
	tv := p.info.Types[call.Fun]
	if tv.IsType() {
		if len(call.Args) == 1 {
			w.convert(wn, call.Args[0], tv.Type)
		}
		return
	}
	if tv.IsBuiltin() {
		return
	}
	if tv.Type == nil {
		w.unresolved(wn, call, call.Pos(), "", "the type checker gave its callee no type")
		return
	}
	if sig, ok := tv.Type.Underlying().(*types.Signature); ok {
		params := sig.Params()
		for i, arg := range call.Args {
			var t types.Type
			switch {
			case sig.Variadic() && i >= params.Len()-1:
				last := params.At(params.Len() - 1).Type()
				if call.Ellipsis.IsValid() {
					t = last
				} else if slice, ok := last.Underlying().(*types.Slice); ok {
					t = slice.Elem()
				}
			case i < params.Len():
				t = params.At(i).Type()
			}
			w.convert(wn, arg, t)
		}
	}
	res := w.resolve(call.Fun, en, p)
	if res.why != "" {
		w.unresolved(wn, call, call.Pos(), "", res.why)
	}
	for _, v := range res.vals {
		switch {
		case v.fn != nil && w.decls[v.fn] != nil:
			node := w.decls[v.fn]
			w.enter(wn, call.Pos(), types.ExprString(call), node, w.bindEnv(node, call, en, p, nil), wn.bubble)
		case v.fn != nil:
			w.outsideCall(wn, en, call, v.fn)
		case v.lit != nil:
			w.enter(wn, call.Pos(), types.ExprString(call), v.lit, w.bindEnv(v.lit, call, en, p, v.env), wn.bubble)
		}
	}
}

// unresolved records a call that does not resolve. Outside a bubble it is also kept as a call
// that may start a bubble unseen when its callee has the type of synctest.Test or synctest.Run.
func (w *walker) unresolved(wn *walkNode, call *ast.CallExpr, pos token.Pos, what, why string) {
	if call != nil {
		what = types.ExprString(call)
	}
	in := wn.fn.holder()
	wn.add(item{kind: kindUnresolved, pos: pos, text: what + ": " + why, in: in})
	if wn.bubble || call == nil {
		return
	}
	callee := wn.fn.pkg.info.TypeOf(call.Fun)
	if callee == nil {
		return
	}
	for _, start := range w.synctestStarts() {
		if types.Identical(callee.Underlying(), start.Type()) {
			wn.add(item{kind: kindHidden, pos: pos, text: fmt.Sprintf("%s: %s; its callee has the type of testing/synctest.%s", what, why, start.Name()), in: in})
			return
		}
	}
}

// synctestStarts are testing/synctest's Test and Run as the listing's importer reads them, so
// their types are identical to the types the listing's packages use; none where the listing
// holds no testing/synctest.
func (w *walker) synctestStarts() []*types.Func {
	if w.starts != nil {
		return w.starts
	}
	w.starts = []*types.Func{}
	if w.l.pkgs["testing/synctest"] == nil {
		return w.starts
	}
	pkg, err := w.l.gc.Import("testing/synctest")
	if err != nil {
		return w.starts
	}
	for _, name := range []string{"Test", "Run"} {
		if fn, ok := pkg.Scope().Lookup(name).(*types.Func); ok {
			w.starts = append(w.starts, fn)
		}
	}
	return w.starts
}

// outsideCall classifies a call of a function outside the repository: a socket operation, a
// socket passed out, a natsd process, the start of a synctest bubble, or synctest's own start
// passed to code that may run it unseen.
func (w *walker) outsideCall(wn *walkNode, en *env, call *ast.CallExpr, fn *types.Func) {
	p := wn.fn.pkg
	in := wn.fn.holder()
	if label := w.socketCall(fn, call, en, p); label != "" {
		wn.add(item{kind: kindSocket, pos: call.Pos(), text: label, in: in})
	}
	for _, arg := range call.Args {
		t := p.info.TypeOf(arg)
		name := socketType(t)
		if name == "" || (isNATSConn(t) && w.inProcessValue(arg, en, p)) {
			continue
		}
		wn.add(item{kind: kindSocket, pos: arg.Pos(), text: fmt.Sprintf("passes a %s to %s", name, funcLabel(fn)), in: in})
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == "testing/synctest" && recvTypeName(fn) == "" {
		switch {
		case fn.Name() == "Test" && len(call.Args) > 1:
			w.bubble(wn, en, call, call.Args[1])
		case fn.Name() == "Run" && len(call.Args) > 0:
			w.bubble(wn, en, call, call.Args[0])
		}
		return
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == "os/exec" && recvTypeName(fn) == "" && (fn.Name() == "Command" || fn.Name() == "CommandContext") {
		for _, arg := range call.Args {
			if tv := p.info.Types[arg]; tv.Value != nil && tv.Value.Kind() == constant.String {
				if value := constant.StringVal(tv.Value); path.Base(value) == "natsd" || path.Base(value) == "nats-server" {
					wn.add(item{kind: kindNATS, pos: call.Pos(), text: fmt.Sprintf("exec.%s(%q)", fn.Name(), value), in: in})
				}
			}
		}
	}
	for _, arg := range call.Args {
		if t := p.info.TypeOf(arg); t == nil || !tracked(t) {
			continue
		}
		for _, v := range w.resolve(arg, en, p).vals {
			if v.fn != nil && v.fn.Pkg() != nil && v.fn.Pkg().Path() == "testing/synctest" && (v.fn.Name() == "Test" || v.fn.Name() == "Run") {
				wn.add(item{kind: kindClockUnresolved, pos: arg.Pos(), text: fmt.Sprintf("%s: passes testing/synctest.%s to %s, outside the repository, so the bubble it starts cannot be judged", types.ExprString(call), v.fn.Name(), funcLabel(fn)), in: in})
			}
		}
	}
}

// bubble walks a synctest bubble's callback in the bubble. A callback made outside the
// repository, such as an unbound parameter of a body walked as a value, runs code the walk
// cannot see.
func (w *walker) bubble(wn *walkNode, en *env, call *ast.CallExpr, callback ast.Expr) {
	in := wn.fn.holder()
	res := w.resolve(callback, en, wn.fn.pkg)
	if res.why != "" {
		wn.add(item{kind: kindClockUnresolved, pos: call.Pos(), text: fmt.Sprintf("%s: its callback does not resolve: %s", types.ExprString(call), res.why), in: in})
	}
	for _, v := range res.vals {
		switch {
		case v.fn != nil && w.decls[v.fn] != nil:
			node := w.decls[v.fn]
			w.enter(wn, callback.Pos(), types.ExprString(callback), node, w.intern(node, nil, nil, true), true)
		case v.fn != nil:
			if label := socketOp(v.fn); label != "" {
				leaf := &walkNode{fn: wn.fn, bubble: true, seen: map[item]bool{}}
				leaf.add(item{kind: kindSocket, pos: callback.Pos(), text: label, in: in})
				wn.children = append(wn.children, leaf)
			}
		case v.lit != nil:
			w.enter(wn, callback.Pos(), types.ExprString(callback), v.lit, w.intern(v.lit, nil, v.env, true), true)
		default:
			wn.add(item{kind: kindClockUnresolved, pos: call.Pos(), text: fmt.Sprintf("%s: its callback %s is a value made outside the repository, so the walk cannot see what runs in the bubble", types.ExprString(call), types.ExprString(callback)), in: in})
		}
	}
}

// convert walks, for a value of a repository type that becomes a value of an interface declared
// outside the repository, each method that interface names, since code outside may call any.
func (w *walker) convert(wn *walkNode, expr ast.Expr, target types.Type) {
	if target == nil {
		return
	}
	iface, ok := target.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 || w.repoInterface(target, iface) {
		return
	}
	src := wn.fn.pkg.info.TypeOf(expr)
	if src == nil || types.IsInterface(src) {
		return
	}
	named, ok := types.Unalias(derefType(src)).(*types.Named)
	if !ok || !w.inRepo(named.Obj().Pkg()) {
		return
	}
	for i := range iface.NumMethods() {
		m := iface.Method(i)
		obj, _, _ := types.LookupFieldOrMethod(src, true, m.Pkg(), m.Name())
		if f, ok := obj.(*types.Func); ok {
			if node := w.decls[f.Origin()]; node != nil {
				w.enter(wn, expr.Pos(), types.ExprString(expr), node, w.intern(node, nil, nil, true), wn.bubble)
			}
		}
	}
}

func (w *walker) repoInterface(target types.Type, iface *types.Interface) bool {
	if named, ok := types.Unalias(target).(*types.Named); ok {
		return w.inRepo(named.Obj().Pkg())
	}
	for i := range iface.NumMethods() {
		if w.inRepo(iface.Method(i).Pkg()) {
			return true
		}
	}
	return false
}

func (w *walker) literalConversions(wn *walkNode, lit *ast.CompositeLit) {
	info := wn.fn.pkg.info
	t := info.TypeOf(lit)
	if t == nil {
		return
	}
	switch u := derefType(t).Underlying().(type) {
	case *types.Struct:
		for i, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					if field, ok := info.Uses[id].(*types.Var); ok {
						w.convert(wn, kv.Value, field.Type())
					}
				}
				continue
			}
			if i < u.NumFields() {
				w.convert(wn, elt, u.Field(i).Type())
			}
		}
	case *types.Slice, *types.Array, *types.Map:
		var key, elem types.Type
		switch u := u.(type) {
		case *types.Slice:
			elem = u.Elem()
		case *types.Array:
			elem = u.Elem()
		case *types.Map:
			key, elem = u.Key(), u.Elem()
		}
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key != nil {
					w.convert(wn, kv.Key, key)
				}
				elt = kv.Value
			}
			w.convert(wn, elt, elem)
		}
	}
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

// socketCall names the socket operation a call of a function outside the repository is, or "".
// A NATS connection is one unless nats.InProcessServer makes it.
func (w *walker) socketCall(fn *types.Func, call *ast.CallExpr, en *env, p *typedPkg) string {
	if label := socketOp(fn); label != "" {
		return label
	}
	if fn.Pkg() == nil || fn.Pkg().Path() != natsPath {
		return ""
	}
	switch recv := recvTypeName(fn); {
	case recv == "" && fn.Name() == "Connect":
		if w.inProcessConnect(call, en, p) {
			return ""
		}
	case recv == "Options" && fn.Name() == "Connect":
	case recv == "Conn":
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if s := p.info.Selections[sel]; s != nil && s.Kind() == types.MethodVal && s.Obj() == fn && w.inProcessValue(sel.X, en, p) {
				return ""
			}
		}
	default:
		return ""
	}
	return funcLabel(fn)
}

// inProcessConnect reports whether a nats.Connect call has an option argument that resolves only
// to calls of nats.InProcessServer.
func (w *walker) inProcessConnect(call *ast.CallExpr, en *env, p *typedPkg) bool {
	for i := 1; i < len(call.Args); i++ {
		var res resolved
		if call.Ellipsis.IsValid() && i == len(call.Args)-1 {
			res = w.elements(call.Args[i], en, p, false)
		} else {
			res = w.resolve(call.Args[i], en, p)
		}
		if res.why == "" && len(res.vals) > 0 && !slices.ContainsFunc(res.vals, func(v value) bool { return !isNATSFunc(v.made, "InProcessServer") }) {
			return true
		}
	}
	return false
}

// inProcessValue reports whether a *nats.Conn expression resolves only to nats.Connect calls
// made with nats.InProcessServer.
func (w *walker) inProcessValue(x ast.Expr, en *env, p *typedPkg) bool {
	res := w.resolve(x, en, p)
	if res.why != "" || len(res.vals) == 0 {
		return false
	}
	for _, v := range res.vals {
		if !isNATSFunc(v.made, "Connect") || !w.inProcessConnect(v.call, v.env, v.pkg) {
			return false
		}
	}
	return true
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

// reached is what one test's walk reaches: the helpers of its own directory, the changed functions
// among them, and each kind of evidence, each as the inventory prints it.
type reached struct {
	helpers, touched, nats, socket, synctest, clock    map[string]bool
	bubbleSocket, unresolved, bubbleUnresolved, hidden map[string]bool
}

// reachOf walks a test from its own body, which its caller, testing, gives no bindings, and
// gathers the evidence of every walk it reaches. Evidence of a body other than the test's own
// names the declaration that holds it.
func (w *walker) reachOf(test *funcNode, changed map[string]string) reached {
	found := reached{
		helpers: map[string]bool{}, touched: map[string]bool{}, nats: map[string]bool{}, socket: map[string]bool{}, synctest: map[string]bool{}, clock: map[string]bool{},
		bubbleSocket: map[string]bool{}, unresolved: map[string]bool{}, bubbleUnresolved: map[string]bool{}, hidden: map[string]bool{},
	}
	fset := w.l.r.fset
	testDir := path.Dir(fset.Position(test.decl.Pos()).Filename)
	seen := map[*walkNode]bool{}
	queue := []*walkNode{w.walk(test, w.intern(test, nil, nil, true), false)}
	for len(queue) > 0 {
		wn := queue[0]
		queue = queue[1:]
		if seen[wn] {
			continue
		}
		seen[wn] = true
		queue = append(queue, wn.children...)
		if decl := wn.fn.decl; decl != nil && decl != test.decl {
			at := fset.Position(decl.Pos())
			if path.Dir(at.Filename) == testDir {
				key := funcKey(decl)
				found.helpers[fmt.Sprintf("%s (%s:%d)", key, at.Filename, at.Line)] = true
				if _, ok := changed[key]; ok {
					found.touched[key] = true
				}
			}
		}
		for _, it := range wn.items {
			at := fset.Position(it.pos)
			where := fmt.Sprintf("%s:%d: %s", at.Filename, at.Line, it.text)
			in := ""
			if it.in != nil && it.in != test.decl {
				in = " in " + funcKey(it.in)
			}
			switch it.kind {
			case kindSocket:
				found.socket[where+in] = true
				if wn.bubble {
					found.bubbleSocket[where+in] = true
				}
			case kindNATS:
				found.nats[where+in] = true
			case kindSynctest:
				found.synctest[where+in] = true
			case kindClock:
				found.clock[where+in] = true
			case kindUnresolved:
				found.unresolved[where] = true
				if wn.bubble {
					found.bubbleUnresolved[where] = true
				}
			case kindClockUnresolved:
				found.bubbleUnresolved[where] = true
			case kindHidden:
				found.hidden[where+", and the test binary links testing/synctest, so it may start a bubble the walk cannot see"] = true
			}
		}
	}
	return found
}
