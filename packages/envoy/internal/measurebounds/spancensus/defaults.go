package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
)

const (
	natsPath      = "github.com/nats-io/nats.go"
	jetstreamPath = natsPath + "/jetstream"
	natsVersion   = "v1.56.1-0.20261214110948-3817e088bf1f"
	modulePath    = "github.com/sjawhar/envoy"
	busPath       = modulePath + "/internal/bus"
	testnatsPath  = modulePath + "/internal/testnats"
	goModPath     = envoyPrefix + "go.mod"
)

type funcRef struct{ path, name string }

func (r funcRef) String() string {
	pkg := path.Base(r.path)
	if r.path == natsPath {
		pkg = "nats"
	}
	return pkg + "." + r.name
}

type defaultSpan struct {
	id, name, value, at string
	field               string
	constants           []string
	opt                 funcRef
	setters             []funcRef
}

type defaultAPI struct {
	fn     funcRef
	method bool
	recv   string
	fixed  int
	spans  []*defaultSpan
	decl   *funcDecl
}

func (a *defaultAPI) String() string {
	if a.method {
		return "(*" + funcRef{a.fn.path, a.recv}.String() + ")." + a.fn.name
	}
	return a.fn.String()
}

var (
	jsWait = &defaultSpan{id: "D1", name: "wait", value: "defaultRequestWait = 5 * time.Second", at: "js.go:303",
		opt: funcRef{natsPath, "JSOpt"}, setters: []funcRef{{natsPath, "MaxWait"}, {natsPath, "Context"}, {testnatsPath, "MaxWait"}}}
	flushTimeout = &defaultSpan{id: "D2", name: "timeout", value: "FlushTimeout(10 * time.Second)", at: "nats.go:6412"}
	apiTimeout   = &defaultSpan{id: "D3", name: "DefaultTimeout", value: "defaultAPITimeout = 5 * time.Second", at: "jetstream/jetstream.go:461",
		opt: funcRef{jetstreamPath, "JetStreamOpt"}, setters: []funcRef{{jetstreamPath, "WithDefaultTimeout"}, {testnatsPath, "RequestTimeout"}}}
	dialTimeout = &defaultSpan{id: "D4", name: "Timeout", value: "DefaultTimeout = 2 * time.Second", at: "nats.go:59",
		opt: funcRef{natsPath, "Option"}, setters: []funcRef{{natsPath, "Timeout"}}}
	requestWait = &defaultSpan{id: "D5", name: "requestWait", field: "requestWait",
		opt: busOption, setters: []funcRef{{busPath, "WithRequestWait"}, {busPath, "WithRequestWaitUntil"}}}
	startGuard = &defaultSpan{id: "D5", name: "startGuard", field: "startGuard",
		opt: busOption, setters: []funcRef{{busPath, "WithStartHangGuard"}, {busPath, "WithStartHangGuardUntil"}, withClock}}
	bucketReadTimeout = &defaultSpan{id: "D5", name: "bucketReadTimeout", field: "bucketReadTimeout",
		opt: busOption, setters: []funcRef{{busPath, "WithBucketReadTimeout"}, {busPath, "WithBucketReadTimeoutUntil"}, withClock}}
	closeSettleBound = &defaultSpan{id: "D5", name: "closeSettleBound", field: "closeSettleBound",
		opt: busOption, setters: []funcRef{{busPath, "WithCloseSettleBound"}}}
	connectTimeout = &defaultSpan{id: "D5", name: "connectTimeout", constants: []string{"connectTimeout"}}
	publishBound   = &defaultSpan{id: "D6", name: "publishBound", constants: []string{"publishBound", "PublishBound"}}
	flushBound     = &defaultSpan{id: "D7", name: "sessionPullFlushBound", constants: []string{"sessionPullFlushBound"}}

	busOption  = funcRef{busPath, "ConnectOption"}
	withClock  = funcRef{busPath, "WithClock"}
	busSpans   = []*defaultSpan{requestWait, startGuard, bucketReadTimeout, closeSettleBound, connectTimeout}
	armedSpans = []*defaultSpan{publishBound, flushBound}
)

var defaultAPIs = []*defaultAPI{
	{fn: funcRef{natsPath, "JetStream"}, method: true, recv: "Conn", spans: []*defaultSpan{jsWait}},
	{fn: funcRef{natsPath, "Flush"}, method: true, recv: "Conn", spans: []*defaultSpan{flushTimeout}},
	{fn: funcRef{jetstreamPath, "New"}, fixed: 1, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{jetstreamPath, "NewWithAPIPrefix"}, fixed: 2, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{jetstreamPath, "NewWithDomain"}, fixed: 2, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{natsPath, "Connect"}, fixed: 1, spans: []*defaultSpan{dialTimeout}},
	{fn: funcRef{busPath, "Connect"}, fixed: 1, spans: busSpans},
	{fn: funcRef{busPath, "ConnectOwningStream"}, fixed: 1, spans: busSpans},
	{fn: funcRef{busPath, "ConnectSessionConsumers"}, fixed: 3, spans: busSpans},
	{fn: funcRef{busPath, "ConnectRoleLane"}, fixed: 3, spans: busSpans},
	{fn: funcRef{busPath, "Dial"}, fixed: 3, spans: []*defaultSpan{connectTimeout}},
}

var defaultSpans = append(append([]*defaultSpan{jsWait, flushTimeout, apiTimeout, dialTimeout}, busSpans...), armedSpans...)

type spanSource struct{ value, at string }

type defaultTable struct {
	funcs         map[funcRef]*funcDecl
	setters       map[*defaultSpan]map[funcRef]*funcDecl
	sources       map[*defaultSpan][]spanSource
	armed         []*defaultAPI
	methods       map[string][]*funcDecl
	packages      map[string]*pkgIndex
	policy        bool
	constructors  map[funcRef]*defaultAPI
	closureWrites map[*ast.FuncLit]optionWriteSet
}

func dirPath(dir string) string {
	return modulePath + "/" + strings.TrimPrefix(dir, envoyPrefix)
}

func (f *srcFile) pkgPath() string {
	if strings.HasSuffix(f.pkgName, "_test") {
		return dirPath(f.dir) + "_test"
	}
	return dirPath(f.dir)
}

func (f *srcFile) importPath(name string) string {
	for _, imp := range f.ast.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		alias := path.Base(p)
		if p == natsPath {
			alias = "nats"
		}
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == name {
			return p
		}
	}
	return ""
}

func ref(f *srcFile, e ast.Expr) (funcRef, bool) {
	switch x := unwrapCallee(e).(type) {
	case *ast.Ident:
		if x.Obj != nil && x.Obj.Kind != ast.Fun && x.Obj.Kind != ast.Typ {
			return funcRef{}, false
		}
		return funcRef{f.pkgPath(), x.Name}, true
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return funcRef{}, false
		}
		if p := f.importPath(id.Name); p != "" {
			return funcRef{p, x.Sel.Name}, true
		}
	}
	return funcRef{}, false
}

func newDefaultTable(dirs []string, pkgs map[string]*pkgIndex) (*defaultTable, error) {
	t := &defaultTable{funcs: map[funcRef]*funcDecl{}, setters: map[*defaultSpan]map[funcRef]*funcDecl{},
		sources: map[*defaultSpan][]spanSource{}, methods: map[string][]*funcDecl{}, packages: map[string]*pkgIndex{}, constructors: map[funcRef]*defaultAPI{}}
	var bus *pkgIndex
	for _, d := range dirs {
		t.packages[dirPath(d)] = pkgs[d]
		if dirPath(d) == busPath {
			bus = pkgs[d]
		}
		for _, list := range pkgs[d].funcs {
			for _, fd := range list {
				if fd.recv == "" && fd.fd.Body != nil {
					t.funcs[funcRef{fd.f.pkgPath(), fd.name}] = fd
				}
				if fd.recv != "" {
					t.methods[fd.name] = append(t.methods[fd.name], fd)
				}
			}
		}
	}
	for _, s := range defaultSpans {
		t.setters[s] = map[funcRef]*funcDecl{}
		for _, r := range s.setters {
			t.setters[s][r] = t.funcs[r]
		}
	}
	if fd := t.funcs[funcRef{busPath, "WithFallbackWaitUntil"}]; fd != nil {
		t.policy = true
		for _, s := range []*defaultSpan{requestWait, startGuard, bucketReadTimeout} {
			t.setters[s][funcRef{busPath, "WithFallbackWaitUntil"}] = fd
		}
	}
	for changed := true; changed; {
		changed = false
		for r, fd := range t.funcs {
			for _, s := range defaultSpans {
				if _, ok := t.setters[s][r]; !ok && len(s.setters) > 0 && returnsOption(fd, s.opt) && returnsCallOf(fd, t.setters[s]) {
					t.setters[s][r] = fd
					changed = true
				}
			}
		}
	}
	constants := map[*defaultSpan]string{}
	var durations map[string]bool
	if bus != nil {
		durations = bus.durationNames()
	}
	for _, s := range defaultSpans {
		switch {
		case s.field == "" && len(s.constants) == 0:
			t.sources[s] = []spanSource{{s.value, natsPath + "@" + natsVersion + "/" + s.at}}
			continue
		case bus == nil:
		case len(s.constants) > 0:
			for _, name := range s.constants {
				if src, _, _, ok := bus.constSource(name, durations); ok {
					if len(t.sources[s]) > 0 {
						return nil, fmt.Errorf("multiple constants of %s that its span %s defaults to", busPath, s.name)
					}
					t.sources[s] = []spanSource{src}
					constants[s] = name
				}
			}
		default:
			t.sources[s] = bus.fallbacks(s.field)
		}
		if len(t.sources[s]) == 0 {
			return nil, fmt.Errorf("no constant of %s that its span %s defaults to", busPath, s.name)
		}
	}
	t.armed = bus.armedAPIs(constants)
	t.findConstructors()
	return t, nil
}

func (pk *pkgIndex) armedAPIs(constants map[*defaultSpan]string) []*defaultAPI {
	var decls []*funcDecl
	for _, list := range pk.funcs {
		for _, fd := range list {
			if fd.fd.Body != nil && !strings.HasSuffix(fd.f.path, "_test.go") {
				decls = append(decls, fd)
			}
		}
	}
	apis := map[*funcDecl]*defaultAPI{}
	for _, s := range armedSpans {
		arms := map[*funcDecl]bool{}
		for _, fd := range decls {
			ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == constants[s] {
					arms[fd] = true
				}
				return !arms[fd]
			})
		}
		for changed := true; changed; {
			changed = false
			for _, fd := range decls {
				if !arms[fd] && pk.callsOneOf(fd, arms) {
					arms[fd] = true
					changed = true
				}
			}
		}
		for fd := range arms {
			a := apis[fd]
			if a == nil {
				a = &defaultAPI{fn: funcRef{busPath, fd.name}, method: fd.recv != "", recv: fd.recv, fixed: len(paramTypes(fd)), decl: fd}
				apis[fd] = a
			}
			a.spans = append(a.spans, s)
		}
	}
	out := make([]*defaultAPI, 0, len(apis))
	for _, a := range apis {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func (pk *pkgIndex) callsOneOf(fd *funcDecl, arms map[*funcDecl]bool) bool {
	found := false
	ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			for _, c := range pk.callees(fd.f, call) {
				found = found || arms[c]
			}
		}
		return !found
	})
	return found
}

func (pk *pkgIndex) callees(f *srcFile, call *ast.CallExpr) []*funcDecl {
	var out []*funcDecl
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		for _, d := range pk.funcs[fn.Name] {
			if d.recv == "" && d.pkgName == f.pkgName {
				out = append(out, d)
			}
		}
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		recv := ownType(f, pk.typeOf(fn.X, 0))
		for _, d := range pk.funcs[fn.Sel.Name] {
			if d.recv != "" && d.recv == recv && d.pkgName == f.pkgName {
				out = append(out, d)
			}
		}
	}
	return out
}

func ownType(f *srcFile, t ast.Expr) string {
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.Ident:
			if f.pkgPath() == busPath {
				return x.Name
			}
			return ""
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && f.importPath(id.Name) == busPath {
				return x.Sel.Name
			}
			return ""
		default:
			return ""
		}
	}
}

func paramTypes(fd *funcDecl) []ast.Expr {
	var out []ast.Expr
	for _, field := range fd.fd.Type.Params.List {
		for range max(1, len(field.Names)) {
			out = append(out, field.Type)
		}
	}
	return out
}

func fits(fd *funcDecl, call *ast.CallExpr) bool {
	params := paramTypes(fd)
	if n := len(params); n > 0 {
		if _, variadic := params[n-1].(*ast.Ellipsis); variadic {
			return len(call.Args) >= n-1
		}
	}
	return len(call.Args) == len(params)
}

func optionsAt(fd *funcDecl, opt funcRef) int {
	params := fd.fd.Type.Params.List
	if len(params) == 0 {
		return -1
	}
	e, ok := params[len(params)-1].Type.(*ast.Ellipsis)
	if !ok {
		return -1
	}
	if r, ok := ref(fd.f, e.Elt); !ok || r != opt {
		return -1
	}
	at := 0
	for _, field := range params[:len(params)-1] {
		at += max(1, len(field.Names))
	}
	return at
}

func returnsOption(fd *funcDecl, opt funcRef) bool {
	res := fd.fd.Type.Results
	if res == nil || len(res.List) != 1 || len(res.List[0].Names) > 1 {
		return false
	}
	t := res.List[0].Type
	if a, ok := t.(*ast.ArrayType); ok {
		t = a.Elt
	}
	r, ok := ref(fd.f, t)
	return ok && r == opt
}

func returnsCallOf(fd *funcDecl, setters map[funcRef]*funcDecl) bool {
	found := false
	ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				ast.Inspect(r, func(n ast.Node) bool {
					if c, ok := n.(*ast.CallExpr); ok {
						if cr, ok := ref(fd.f, c.Fun); ok {
							if _, set := setters[cr]; set {
								found = true
							}
						}
					}
					return !found
				})
			}
			return false
		}
		return true
	})
	return found
}

func (pk *pkgIndex) constSource(name string, durations map[string]bool) (spanSource, *srcFile, int, bool) {
	v, ok := pk.vars[name]
	if !ok || !v.isConst || v.f.scope || v.i >= len(v.spec.Values) || !durations[name] {
		return spanSource{}, nil, 0, false
	}
	val := v.spec.Values[v.i]
	line := v.f.tf.Line(v.spec.Names[v.i].Pos())
	return spanSource{
		value: name + " = " + collapse(v.f.src[v.f.tf.Offset(val.Pos()):v.f.tf.Offset(val.End())]),
		at:    v.f.path + ":" + strconv.Itoa(line),
	}, v.f, line, true
}

func holdsField(e ast.Node, names map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && names[s.Sel.Name] {
			found = true
		}
		return !found
	})
	return found
}

func (pk *pkgIndex) fallbacks(field string) []spanSource {
	target := pk.declaredField(pk.structOf(&ast.Ident{Name: "Client"}), field, 0)
	if target != nil && !isDuration(target.Type) {
		return pk.policyFallbacks(target)
	}
	type found struct {
		f    *srcFile
		line int
		src  spanSource
	}
	var list []found
	seen := map[string]bool{}
	reads := map[string]bool{field: true}
	durations := pk.durationNames()
	consider := func(e ast.Expr) {
		id, ok := e.(*ast.Ident)
		if !ok || seen[id.Name] {
			return
		}
		if src, f, line, ok := pk.constSource(id.Name, durations); ok {
			seen[id.Name] = true
			list = append(list, found{f, line, src})
		}
	}
	for _, f := range pk.files {
		if f.scope {
			continue
		}
		for _, decl := range f.ast.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !holdsField(fd.Body, reads) {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					for _, r := range x.Results {
						consider(r)
					}
				case *ast.AssignStmt:
					for _, r := range x.Rhs {
						consider(r)
					}
				case *ast.CallExpr:
					if s, ok := x.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Or" && f.importPath(baseName(s.X)) == "cmp" && holdsField(x, reads) {
						for _, a := range x.Args {
							consider(a)
						}
					}
				}
				return true
			})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].f.path != list[j].f.path {
			return list[i].f.path < list[j].f.path
		}
		return list[i].line < list[j].line
	})
	out := make([]spanSource, len(list))
	for i, x := range list {
		out[i] = x.src
	}
	return out
}

type policyOrigin uint8

const (
	policyForeign policyOrigin = 1 << iota
	policyExplicit
	policyFallback
	policyZero
)

func (pk *pkgIndex) policyValue(s sourceExpr, target *ast.Field, active map[*funcDecl]bool, depth int) bool {
	origin := pk.policyOrigin(s, target, active, depth)
	return origin&policyExplicit != 0 && origin&policyForeign == 0
}

func (pk *pkgIndex) policyOrigin(s sourceExpr, target *ast.Field, active map[*funcDecl]bool, depth int) policyOrigin {
	if depth > maxDepth || s.e == nil {
		return policyForeign
	}
	switch x := s.e.(type) {
	case *ast.ParenExpr:
		return pk.policyOrigin(s.with(x.X), target, active, depth+1)
	case *ast.Ident:
		if value, ok := s.local(x); ok {
			return pk.policyOrigin(value, target, active, depth+1)
		}
	case *ast.SelectorExpr:
		if !policyFieldUnchanged(s.with(x.X), x.Sel.Name) {
			return policyForeign
		}
		if bound := pk.boundReceiver(s.with(x.X), depth+1); bound.e != nil {
			copy := *x
			copy.X = bound.e
			return pk.policyOrigin(bound.with(&copy), target, active, depth+1)
		}
		one, _ := pk.fieldDecls(x, 0)
		if one == target {
			return policyExplicit
		}
		fallback := pk.declaredField(pk.structOf(&ast.Ident{Name: "Client"}), "fallbackWaitUntil", 0)
		if one != nil && one == fallback {
			return policyFallback
		}
		return pk.policyOrigin(s.with(x.X), target, active, depth+1)
	case *ast.CompositeLit:
		if baseName(x.Type) != baseName(target.Type) {
			return policyForeign
		}
		if len(x.Elts) == 0 {
			return policyZero
		}
		origin := policyOrigin(0)
		for _, element := range x.Elts {
			keyed, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return policyForeign
			}
			key, ok := keyed.Key.(*ast.Ident)
			if !ok || key.Name != "span" && key.Name != "end" {
				return policyForeign
			}
			part := pk.policyOrigin(s.with(keyed.Value), target, active, depth+1)
			if key.Name != "end" || part != policyFallback {
				return policyForeign
			}
			origin |= part
		}
		return origin
	case *ast.BinaryExpr:
		left := pk.policyOrigin(s.with(x.X), target, active, depth+1)
		right := pk.policyOrigin(s.with(x.Y), target, active, depth+1)
		switch x.Op {
		case token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ, token.LAND, token.LOR:
			return (left | right) &^ policyForeign
		}
		return left | right
	case *ast.UnaryExpr:
		return pk.policyOrigin(s.with(x.X), target, active, depth+1)
	case *ast.CallExpr:
		if sel, ok := unwrapCallee(x.Fun).(*ast.SelectorExpr); ok {
			receiver := pk.policyOrigin(s.with(sel.X), target, active, depth+1)
			if receiver&policyForeign != 0 {
				if baseName(pk.typeOf(sel.X, 0)) == baseName(target.Type) {
					return policyForeign
				}
			}
		}
		callees := pk.policyCallees(s.f, x)
		if len(callees) != 1 {
			return policyForeign
		}
		fd := callees[0]
		if active[fd] || fd.fd.Body == nil || fd.f.scope {
			return policyForeign
		}
		active[fd] = true
		defer delete(active, fd)
		body := bindSource(fd, s)
		origin := policyOrigin(0)
		for _, value := range returnValues(fd) {
			part := pk.policyOrigin(body.with(value), target, active, depth+1)
			if part == policyForeign && returnsDuration(fd) && fd.fd.Recv != nil && baseName(fd.fd.Recv.List[0].Type) == baseName(target.Type) && policyProjectionTerminal(body.with(value)) {
				continue
			}
			origin |= part
		}
		if origin != 0 {
			return origin
		}
	}
	return policyForeign
}

func (pk *pkgIndex) boundReceiver(s sourceExpr, depth int) sourceExpr {
	if depth > maxDepth {
		return sourceExpr{}
	}
	switch x := s.e.(type) {
	case *ast.ParenExpr:
		return pk.boundReceiver(s.with(x.X), depth+1)
	case *ast.Ident:
		if _, bound := s.bindings[x.Obj]; bound {
			if value, ok := s.local(x); ok {
				return value
			}
			return s.with(&ast.BadExpr{})
		}
	}
	return sourceExpr{}
}

func (pk *pkgIndex) policyFallbacks(target *ast.Field) []spanSource {
	durations := pk.durationNames()
	type found struct {
		f    *srcFile
		line int
		src  spanSource
	}
	sources := map[string]found{}
	unresolved := false
	var consider func(sourceExpr, int) bool
	consider = func(s sourceExpr, depth int) bool {
		if depth > maxDepth || s.e == nil {
			return false
		}
		id, ok := s.e.(*ast.Ident)
		if !ok {
			return false
		}
		v, ok := pk.vars[id.Name]
		if ok && (id.Obj == nil || id.Obj.Decl == v.spec) {
			if src, f, line, ok := pk.constSource(id.Name, durations); ok {
				sources[id.Name] = found{f, line, src}
				return true
			}
			return false
		}
		if value, ok := s.local(id); ok {
			return consider(value, depth+1)
		}
		return false
	}
	depends := func(s sourceExpr) bool { return pk.policyValue(s, target, map[*funcDecl]bool{}, 0) }
	active := map[*funcDecl]bool{}
	var scan func(*funcDecl, sourceExpr, int)
	scan = func(fd *funcDecl, s sourceExpr, depth int) {
		if active[fd] || fd.f.scope || fd.fd.Body == nil {
			return
		}
		if depth > maxDepth {
			unresolved = true
			return
		}
		active[fd] = true
		defer delete(active, fd)
		ast.Inspect(fd.fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				r, ok := ref(fd.f, x.Fun)
				if ok && r == (funcRef{"cmp", "Or"}) {
					for _, arg := range x.Args {
						if depends(s.with(arg)) {
							for _, fallback := range x.Args {
								if !depends(s.with(fallback)) && !consider(s.with(fallback), 0) {
									unresolved = true
								}
							}
							break
						}
					}
				}
				if sel, ok := unwrapCallee(x.Fun).(*ast.SelectorExpr); ok && depends(s.with(sel.X)) {
					for _, callee := range pk.policyCallees(fd.f, x) {
						scan(callee, bindSource(callee, s.with(x)), depth+1)
					}
				}
			case *ast.BlockStmt:
				if !returnsDuration(fd) {
					return true
				}
				for i, stmt := range x.List {
					guard, ok := stmt.(*ast.IfStmt)
					if !ok || guard.Else != nil {
						continue
					}
					inner := s
					if init, ok := guard.Init.(*ast.AssignStmt); ok && len(init.Lhs) == len(init.Rhs) {
						inner.bindings = map[*ast.Object]sourceExpr{}
						for key, value := range s.bindings {
							inner.bindings[key] = value
						}
						for j, lhs := range init.Lhs {
							if id, ok := lhs.(*ast.Ident); ok {
								inner.bindings[id.Obj] = s.with(init.Rhs[j])
							}
						}
					}
					returnsPolicy := false
					if len(guard.Body.List) == 1 {
						if ret, ok := guard.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 && depends(inner.with(ret.Results[0])) {
							returnsPolicy = positivePolicyGuard(guard.Cond, ret.Results[0])
						}
					}
					if !returnsPolicy {
						continue
					}
					if i+1 >= len(x.List) {
						unresolved = true
						continue
					}
					ret, ok := x.List[i+1].(*ast.ReturnStmt)
					if !ok || len(ret.Results) == 0 {
						unresolved = true
						continue
					}
					for _, value := range ret.Results {
						if !consider(s.with(value), 0) {
							unresolved = true
						}
					}
				}
			}
			return true
		})
	}
	for _, list := range pk.funcs {
		for _, fd := range list {
			scan(fd, sourceExpr{f: fd.f, encl: fd.fd.Body}, 0)
		}
	}
	if unresolved {
		return nil
	}
	list := make([]found, 0, len(sources))
	for _, source := range sources {
		list = append(list, source)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].f.path != list[j].f.path {
			return list[i].f.path < list[j].f.path
		}
		return list[i].line < list[j].line
	})
	out := make([]spanSource, len(list))
	for i, source := range list {
		out[i] = source.src
	}
	return out
}

func (pk *pkgIndex) hasMethod(name string) bool {
	for _, d := range pk.funcs[name] {
		if d.recv != "" {
			return true
		}
	}
	return false
}

func (t *defaultTable) function(r funcRef) *defaultAPI {
	for _, list := range [][]*defaultAPI{defaultAPIs, t.armed} {
		for _, a := range list {
			if a.fn == r && !a.method {
				return a
			}
		}
	}
	if a := t.constructors[r]; a != nil {
		return a
	}
	return nil
}

func (pk *pkgIndex) defaultCall(f *srcFile, call *ast.CallExpr, t *defaultTable) (*defaultAPI, token.Pos) {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if r, ok := ref(f, fn); ok {
			return t.function(r), fn.Pos()
		}
	case *ast.SelectorExpr:
		if r, ok := ref(f, fn); ok {
			return t.function(r), fn.Sel.Pos()
		}
		if pk.isPackage(fn.X) {
			return nil, 0
		}
		if a := pk.natsMethod(fn, call); a != nil {
			return a, fn.Sel.Pos()
		}
		if a := pk.busMethod(f, fn, call, t); a != nil {
			return a, fn.Sel.Pos()
		}
	}
	return nil, 0
}

func (pk *pkgIndex) natsMethod(fn *ast.SelectorExpr, call *ast.CallExpr) *defaultAPI {
	var a *defaultAPI
	for _, c := range defaultAPIs {
		if c.method && c.fn == (funcRef{natsPath, fn.Sel.Name}) {
			a = c
		}
	}
	if a == nil || a.spans[0] == flushTimeout && len(call.Args) > 0 {
		return nil
	}
	if t := pk.typeOf(fn.X, 0); t != nil {
		if pk.natsType(t, 0) != "Conn" {
			return nil
		}
		return a
	}
	if pk.hasMethod(fn.Sel.Name) {
		return nil
	}
	for i, arg := range call.Args {
		if _, isCall := arg.(*ast.CallExpr); !isCall && (!call.Ellipsis.IsValid() || i != len(call.Args)-1) {
			return nil
		}
	}
	return a
}

func (pk *pkgIndex) busMethod(f *srcFile, fn *ast.SelectorExpr, call *ast.CallExpr, t *defaultTable) *defaultAPI {
	var cands []*defaultAPI
	for _, a := range t.armed {
		if a.method && a.fn.name == fn.Sel.Name && fits(a.decl, call) {
			cands = append(cands, a)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	if tp := pk.typeOf(fn.X, 0); tp != nil {
		recv := ownType(f, tp)
		for _, a := range cands {
			if a.recv == recv {
				return a
			}
		}
		return nil
	}
	if len(cands) != 1 {
		return nil
	}
	for _, d := range t.methods[fn.Sel.Name] {
		if d != cands[0].decl && fits(d, call) {
			return nil
		}
	}
	return cands[0]
}

func (pk *pkgIndex) defaultCalls(f *srcFile, t *defaultTable) []entry {
	var out []entry
	for _, decl := range f.ast.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			a, at := pk.defaultCall(f, call, t)
			if a == nil {
				return true
			}
			var opts []ast.Expr
			if len(call.Args) > a.fixed {
				opts = call.Args[a.fixed:]
			}
			var states, flags []string
			for _, s := range a.spans {
				w := &optionWalk{pk: pk, t: t, f: f, encl: decl, setters: t.setters[s], opt: s.opt, visited: map[*ast.Object]bool{}, span: s}
				for i, o := range opts {
					if len(w.setters) > 0 {
						w.expr(o, call.Ellipsis.IsValid() && i == len(opts)-1)
					}
				}
				if t.policy && (s == requestWait || s == startGuard || s == bucketReadTimeout) || a.decl != nil && s == jsWait {
					w.policyOptions(a, sourceExpr{f: f, encl: decl, e: call}, opts)
				}
				state, flag := w.state()
				states = append(states, state)
				flags = append(flags, s.name+"="+flag)
			}
			line := f.tf.Line(at)
			out = append(out, entry{file: f.path, line: line, kind: kindDefault, col: f.tf.Position(at).Column,
				ids: []string{a.spans[0].id}, flag: strings.Join(flags, ";"), states: states, text: clean(f.lines[line-1])})
			return true
		})
	}
	return out
}

type optionWalk struct {
	pk                 *pkgIndex
	t                  *defaultTable
	f                  *srcFile
	encl               ast.Node
	setters            map[funcRef]*funcDecl
	opt                funcRef
	visited            map[*ast.Object]bool
	set, unseen        string
	span               *defaultSpan
	selected, fallback policyFact
	clock              policyFact
	retained           policyFact
	policyMode         bool
	active             map[*funcDecl]bool
}

const (
	stateLeft      = "left"
	stateSet       = "set"
	stateUnseen    = "unseen"
	stateSpan      = "span"
	stateUntil     = "until"
	stateUnbounded = "unbounded"
)

func (w *optionWalk) state() (string, string) {
	state, flag := stateLeft, stateLeft
	switch {
	case w.set != "":
		state, flag = stateSet, stateSet+":"+w.set
	case w.unseen != "":
		state, flag = stateUnseen, stateUnseen+":"+w.unseen
	}
	if !w.policyMode {
		return state, flag
	}
	fact, origin := w.selected, "explicit"
	if fact.kind == "" {
		fact, origin = w.fallback, "fallback"
	}
	if fact.kind == "" {
		fact, origin = w.clock, "clock"
	}
	effective := "deployed"
	if fact.kind != "" {
		effective = origin + "-" + fact.kind + ":" + fact.source
	}
	if w.span == jsWait {
		retained := "unset"
		if w.retained.kind != "" {
			retained = w.retained.kind + ":" + w.retained.source
		}
		covered := "native"
		if w.selected.kind == stateSpan {
			covered = "explicit-span"
		} else if w.selected.kind != "" || w.retained.kind == stateUnseen {
			covered = "unseen"
		} else if w.retained.kind != "" {
			covered = "retained-noEnd"
		}
		return state, flag + "|effective-native:" + effective + "|retained:" + retained + "|covered:" + covered
	}
	return state, flag + "|effective:" + effective
}

func (w *optionWalk) text(e ast.Node) string {
	return collapse(w.f.src[w.f.tf.Offset(e.Pos()):w.f.tf.Offset(e.End())])
}

func (w *optionWalk) see(e ast.Node) {
	if w.unseen == "" {
		w.unseen = w.text(e)
	}
}

func (w *optionWalk) expr(e ast.Expr, list bool) {
	if w.set != "" {
		return
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		w.expr(x.X, list)
	case *ast.SliceExpr:
		w.expr(x.X, true)
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			w.expr(el, false)
		}
	case *ast.Ident:
		w.ident(x)
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "append" && id.Obj == nil {
			for i, a := range x.Args {
				w.expr(a, i == 0 || x.Ellipsis.IsValid() && i == len(x.Args)-1)
			}
			return
		}
		if r, ok := ref(w.f, x.Fun); ok {
			if _, set := w.setters[r]; set {
				w.set = w.text(x.Fun)
				return
			}
			if fd := w.t.funcs[r]; fd != nil {
				if at := optionsAt(fd, w.opt); at >= 0 {
					for i := at; i < len(x.Args); i++ {
						w.expr(x.Args[i], x.Ellipsis.IsValid() && i == len(x.Args)-1)
					}
				}
				return
			}
		}
		if list {
			w.see(x.Fun)
		}
	default:
		w.see(e)
	}
}

func (w *optionWalk) ident(id *ast.Ident) {
	if id.Obj == nil {
		w.see(id)
		return
	}
	if w.visited[id.Obj] {
		return
	}
	w.visited[id.Obj] = true
	switch d := id.Obj.Decl.(type) {
	case *ast.ValueSpec:
		if v, ok := w.pk.vars[id.Name]; ok && v.spec == d {
			w.see(id)
			return
		}
	case *ast.AssignStmt:
		if u, ok := d.Rhs[0].(*ast.UnaryExpr); ok && u.Op == token.RANGE {
			w.see(id)
			return
		}
	default:
		w.see(id)
		return
	}
	ast.Inspect(w.encl, func(n ast.Node) bool {
		var lhs, rhs []ast.Expr
		switch s := n.(type) {
		case *ast.AssignStmt:
			if s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
				return true
			}
			lhs, rhs = s.Lhs, s.Rhs
		case *ast.ValueSpec:
			for _, nm := range s.Names {
				lhs = append(lhs, nm)
			}
			rhs = s.Values
		default:
			return true
		}
		for i, l := range lhs {
			if li, ok := l.(*ast.Ident); ok && li.Obj == id.Obj {
				if len(lhs) == len(rhs) {
					w.expr(rhs[i], true)
				} else if len(rhs) == 1 {
					w.expr(rhs[0], true)
				}
			}
		}
		return true
	})
}

func printDefaults(t *defaultTable) {
	w := bufio.NewWriter(os.Stdout)
	names := func(s *defaultSpan) string {
		var list []string
		for r := range t.setters[s] {
			list = append(list, r.String())
		}
		if len(list) == 0 {
			return "-"
		}
		sort.Strings(list)
		return strings.Join(list, ",")
	}
	rows := 0
	for _, a := range t.allAPIs() {
		for _, s := range a.spans {
			for _, src := range t.sources[s] {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", s.id, a, s.name, src.value, src.at, names(s))
				rows++
			}
		}
	}
	type setter struct {
		name, at string
		spans    []string
	}
	bySetter := map[funcRef]*setter{}
	var setters []*setter
	for _, s := range defaultSpans {
		for r, fd := range t.setters[s] {
			st := bySetter[r]
			if st == nil {
				st = &setter{name: r.String(), at: "-"}
				if fd != nil {
					st.at = fd.f.path + ":" + strconv.Itoa(fd.f.tf.Line(fd.fd.Pos()))
				}
				bySetter[r] = st
				setters = append(setters, st)
			}
			st.spans = append(st.spans, s.id+"."+s.name)
		}
	}
	sort.Slice(setters, func(i, j int) bool {
		if setters[i].name != setters[j].name {
			return setters[i].name < setters[j].name
		}
		return setters[i].at < setters[j].at
	})
	for _, st := range setters {
		fmt.Fprintf(w, "setter\t%s\t%s\t%s\n", st.name, st.at, strings.Join(st.spans, ","))
	}
	fmt.Fprintf(w, "# counts defaults=%d setters=%d\n", rows, len(setters))
	w.Flush()
}

func countSetters(t *defaultTable) int {
	all := map[funcRef]bool{}
	for _, s := range defaultSpans {
		for r := range t.setters[s] {
			all[r] = true
		}
	}
	return len(all)
}

func natsPin(gomod []byte) string {
	for _, line := range strings.Split(string(gomod), "\n") {
		fs := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require"))
		if len(fs) >= 2 && fs[0] == natsPath {
			return fs[1]
		}
	}
	return ""
}

type policyFact struct{ kind, source string }

func sourceText(s sourceExpr) string {
	if s.e == nil || !s.e.Pos().IsValid() {
		return ""
	}
	return collapse(s.f.src[s.f.tf.Offset(s.e.Pos()):s.f.tf.Offset(s.e.End())])
}

func (t *defaultTable) valueKind(s sourceExpr, duration bool, depth int) string {
	if depth > maxDepth || s.e == nil {
		return stateUnseen
	}
	switch x := s.e.(type) {
	case *ast.ParenExpr:
		return t.valueKind(s.with(x.X), duration, depth+1)
	case *ast.Ident:
		if value, ok := s.local(x); ok {
			return t.valueKind(value, duration, depth+1)
		}
		if pk := t.packages[dirPath(s.f.dir)]; pk != nil {
			if v, ok := pk.vars[x.Name]; ok && v.isConst && (x.Obj == nil || x.Obj.Decl == v.spec) && v.i < len(v.spec.Values) {
				return t.valueKind(sourceExpr{f: v.f, encl: v.spec, e: v.spec.Values[v.i]}, duration, depth+1)
			}
		}
	case *ast.CompositeLit:
		if !duration && len(x.Elts) == 0 {
			if r, ok := ref(s.f, x.Type); ok && r == (funcRef{modulePath + "/clock", "Deadline"}) {
				return ""
			}
		}
	case *ast.CallExpr:
		r, ok := ref(s.f, x.Fun)
		if !ok {
			break
		}
		if duration && isDuration(x.Fun) && len(x.Args) == 1 {
			return t.valueKind(s.with(x.Args[0]), true, depth+1)
		}
		if !duration && r == (funcRef{modulePath + "/clock", "DeadlineAt"}) && len(x.Args) == 2 {
			if id, ok := x.Args[1].(*ast.Ident); ok && id.Obj == nil {
				if id.Name == "false" {
					return stateUnbounded
				}
				if id.Name == "true" {
					if call, ok := x.Args[0].(*ast.CallExpr); ok {
						if r, ok := ref(s.f, call.Fun); ok && r == (funcRef{"time", "Date"}) && nonzeroDate(s.with(call)) {
							return stateUntil
						}
					}
				}
			}
		}
		if !duration && r == (funcRef{testnatsPath, "GiveUpDeadline"}) {
			return stateUnseen
		}
		if fd := t.funcs[r]; fd != nil {
			values := returnValues(fd)
			if len(values) == 1 {
				return t.valueKind(bindSource(fd, s).with(values[0]), duration, depth+1)
			}
		}
	}
	if duration {
		if value := t.durationValue(s, depth); value.Kind() == constant.Int {
			if constant.Sign(value) == 0 {
				return ""
			}
			return stateSpan
		}
	}
	return stateUnseen
}

func (t *defaultTable) durationValue(s sourceExpr, depth int) constant.Value {
	if depth > maxDepth || s.e == nil {
		return constant.MakeUnknown()
	}
	switch x := s.e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.INT {
			return constant.MakeFromLiteral(x.Value, x.Kind, 0)
		}
	case *ast.ParenExpr:
		return t.durationValue(s.with(x.X), depth+1)
	case *ast.Ident:
		if value, ok := s.local(x); ok {
			return t.durationValue(value, depth+1)
		}
		if pk := t.packages[dirPath(s.f.dir)]; pk != nil {
			if v, ok := pk.vars[x.Name]; ok && v.isConst && (x.Obj == nil || x.Obj.Decl == v.spec) && v.i < len(v.spec.Values) {
				return t.durationValue(sourceExpr{f: v.f, encl: v.spec, e: v.spec.Values[v.i]}, depth+1)
			}
		}
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil && s.f.importPath(id.Name) == "time" {
			if n, ok := durationUnits[x.Sel.Name]; ok {
				return constant.MakeInt64(n)
			}
		}
	case *ast.UnaryExpr:
		if x.Op == token.ADD || x.Op == token.SUB {
			return constant.UnaryOp(x.Op, t.durationValue(s.with(x.X), depth+1), 0)
		}
	case *ast.BinaryExpr:
		left, right := t.durationValue(s.with(x.X), depth+1), t.durationValue(s.with(x.Y), depth+1)
		if left.Kind() != constant.Int || right.Kind() != constant.Int {
			break
		}
		switch x.Op {
		case token.ADD, token.SUB, token.MUL:
			return constant.BinaryOp(left, x.Op, right)
		case token.QUO, token.REM:
			if constant.Sign(right) != 0 {
				return constant.BinaryOp(left, x.Op, right)
			}
		}
	case *ast.CallExpr:
		if isDuration(x.Fun) && len(x.Args) == 1 {
			return t.durationValue(s.with(x.Args[0]), depth+1)
		}
	}
	return constant.MakeUnknown()
}

func (w *optionWalk) policyOptions(a *defaultAPI, call sourceExpr, opts []ast.Expr) {
	w.policyMode = true
	w.active = map[*funcDecl]bool{}
	if a.decl != nil && w.span == jsWait {
		w.constructor(call, 0)
		return
	}
	c := call.e.(*ast.CallExpr)
	for i, option := range opts {
		w.policyExpr(call.with(option), c.Ellipsis.IsValid() && i == len(opts)-1, 0)
	}
}

func (w *optionWalk) policyUnknown(s sourceExpr) {
	fact := policyFact{kind: stateUnseen, source: sourceText(s)}
	if fact.source == "" {
		fact.source = "unresolved"
	}
	w.selected, w.fallback = fact, fact
}

func (w *optionWalk) policyExpr(s sourceExpr, list bool, depth int) {
	if depth > maxDepth || s.e == nil {
		w.policyUnknown(s)
		return
	}
	switch x := s.e.(type) {
	case *ast.ParenExpr:
		w.policyExpr(s.with(x.X), list, depth+1)
	case *ast.SliceExpr:
		if x.Low != nil || x.High != nil || x.Max != nil {
			w.policyUnknown(s)
			return
		}
		w.policyExpr(s.with(x.X), true, depth+1)
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			w.policyExpr(s.with(el), false, depth+1)
		}
	case *ast.Ident:
		if x.Name == "nil" && x.Obj == nil {
			return
		}
		if value, ok := s.local(x); ok {
			w.policyExpr(value, list, depth+1)
		} else {
			w.policyUnknown(s)
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "append" && id.Obj == nil {
			for i, arg := range x.Args {
				w.policyExpr(s.with(arg), i == 0 || x.Ellipsis.IsValid() && i == len(x.Args)-1, depth+1)
			}
			return
		}
		r, ok := ref(s.f, x.Fun)
		if !ok {
			w.policyUnknown(s)
			return
		}
		fallback := r == (funcRef{busPath, "WithFallbackWaitUntil"})
		explicit := false
		for _, setter := range w.span.setters {
			explicit = explicit || setter == r && setter != withClock
		}
		if w.span == jsWait && (r == (funcRef{natsPath, "MaxWait"}) || r == (funcRef{testnatsPath, "MaxWait"}) || r == (funcRef{natsPath, "Context"})) {
			kind := stateUnseen
			if r.path == natsPath && r.name == "MaxWait" && len(x.Args) == 1 {
				kind = w.t.valueKind(s.with(x.Args[0]), true, 0)
			}
			w.selected = policyFact{kind: kind, source: sourceText(s.with(x.Fun))}
			return
		}
		if fallback || explicit {
			if len(x.Args) != 1 {
				w.policyUnknown(s)
				return
			}
			duration := !fallback && !strings.HasSuffix(r.name, "Until")
			kind := w.t.valueKind(s.with(x.Args[0]), duration, 0)
			if duration && (w.span == startGuard || w.span == bucketReadTimeout) {
				value := w.t.durationValue(s.with(x.Args[0]), 0)
				if value.Kind() == constant.Int && constant.Sign(value) <= 0 {
					kind = ""
				}
			}
			fact := policyFact{kind: kind, source: sourceText(s.with(x.Fun))}
			if fallback {
				w.fallback = fact
			} else {
				w.selected = fact
			}
			return
		}
		if r == withClock {
			if w.span != requestWait {
				w.clock = policyFact{kind: stateUnseen, source: sourceText(s)}
			}
			return
		}
		fd := w.t.funcs[r]
		if fd == nil || w.active[fd] {
			w.policyUnknown(s)
			return
		}
		if literal := w.t.optionLiteral(fd); literal != nil && !list {
			w.optionEffects(s, literal)
			return
		}
		values := returnValues(fd)
		if len(values) != 1 {
			w.policyUnknown(s)
			return
		}
		w.active[fd] = true
		w.policyExpr(bindSource(fd, s).with(values[0]), list, depth+1)
		delete(w.active, fd)
	default:
		w.policyUnknown(s)
	}
}

func (t *defaultTable) findConstructors() {
	root := funcRef{busPath, "JetStreamUntil"}
	fd := t.funcs[root]
	if fd == nil {
		return
	}
	t.constructors[root] = &defaultAPI{fn: root, fixed: 3, spans: []*defaultSpan{jsWait}, decl: fd}
	for changed := true; changed; {
		changed = false
		for r, fd := range t.funcs {
			if t.constructors[r] != nil || fd.fd.Type.Results == nil {
				continue
			}
			results := fd.fd.Type.Results.List
			if len(results) == 0 {
				continue
			}
			result, ok := ref(fd.f, results[0].Type)
			if !ok || result != (funcRef{natsPath, "JetStreamContext"}) {
				continue
			}
			reached := false
			body := sourceExpr{f: fd.f, encl: fd.fd.Body}
			for _, value := range returnValues(fd) {
				reached = reached || t.constructorValue(body.with(value), 0)
			}
			if !reached && len(results[0].Names) > 0 {
				reached = t.constructorValue(body.with(results[0].Names[0]), 0)
			}
			if reached {
				fixed := optionsAt(fd, jsWait.opt)
				if fixed < 0 {
					fixed = len(paramTypes(fd))
				}
				t.constructors[r] = &defaultAPI{fn: r, fixed: fixed, spans: []*defaultSpan{jsWait}, decl: fd}
				changed = true
			}
		}
	}
}

func (w *optionWalk) constructor(s sourceExpr, depth int) {
	call, ok := s.e.(*ast.CallExpr)
	if !ok || depth > maxDepth {
		w.constructorUnknown(s)
		return
	}
	r, ok := ref(s.f, call.Fun)
	if !ok {
		w.constructorUnknown(s)
		return
	}
	a := w.t.constructors[r]
	if a == nil || w.active[a.decl] {
		w.constructorUnknown(s)
		return
	}
	if r == (funcRef{busPath, "JetStreamUntil"}) {
		if len(call.Args) < 3 {
			w.constructorUnknown(s)
			return
		}
		w.retained = policyFact{kind: w.t.valueKind(s.with(call.Args[2]), false, 0), source: sourceText(s.with(call.Fun))}
		for i := 3; i < len(call.Args); i++ {
			w.policyExpr(s.with(call.Args[i]), call.Ellipsis.IsValid() && i == len(call.Args)-1, 0)
		}
		return
	}
	values := returnValues(a.decl)
	if len(values) != 1 {
		w.constructorUnknown(s)
		return
	}
	body := bindSource(a.decl, s).with(values[0])
	for i := 0; i <= maxDepth; i++ {
		switch value := body.e.(type) {
		case *ast.ParenExpr:
			body = body.with(value.X)
			continue
		case *ast.Ident:
			if resolved, ok := body.local(value); ok {
				body = resolved
				continue
			}
		case *ast.CallExpr:
			w.active[a.decl] = true
			w.constructor(body, depth+1)
			delete(w.active, a.decl)
			return
		}
		break
	}
	w.constructorUnknown(s)
}

func (t *defaultTable) allAPIs() []*defaultAPI {
	out := append(append([]*defaultAPI{}, defaultAPIs...), t.armed...)
	var constructors []*defaultAPI
	for _, a := range t.constructors {
		constructors = append(constructors, a)
	}
	sort.Slice(constructors, func(i, j int) bool { return constructors[i].String() < constructors[j].String() })
	return append(out, constructors...)
}

func (pk *pkgIndex) policyCallees(f *srcFile, call *ast.CallExpr) []*funcDecl {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if fn.Obj != nil && fn.Obj.Kind != ast.Fun {
			return nil
		}
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		tp := pk.typeOf(fn.X, 0)
		if tp == nil {
			return nil
		}
		if fd := pk.method(baseName(tp), fn.Sel.Name, 0); fd != nil && fd.pkgName == f.pkgName {
			return []*funcDecl{fd}
		}
		return nil
	}
	return pk.callees(f, call)
}

func (t *defaultTable) constructorValue(s sourceExpr, depth int) bool {
	if depth > maxDepth || s.e == nil {
		return false
	}
	switch x := s.e.(type) {
	case *ast.ParenExpr:
		return t.constructorValue(s.with(x.X), depth+1)
	case *ast.Ident:
		if x.Obj == nil || s.encl == nil {
			return false
		}
		if value, ok := s.local(x); ok && t.constructorValue(value, depth+1) {
			return true
		}
		found := false
		ast.Inspect(s.encl, func(n ast.Node) bool {
			if found {
				return false
			}
			var lhs, rhs []ast.Expr
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				lhs, rhs = n.Lhs, n.Rhs
			case *ast.ValueSpec:
				for _, name := range n.Names {
					lhs = append(lhs, name)
				}
				rhs = n.Values
			default:
				return true
			}
			for i, left := range lhs {
				if name, ok := left.(*ast.Ident); ok && name.Obj == x.Obj {
					if len(lhs) == len(rhs) {
						found = found || t.constructorValue(s.with(rhs[i]), depth+1)
					} else if len(rhs) == 1 && i == 0 {
						found = found || t.constructorValue(s.with(rhs[0]), depth+1)
					}
				}
			}
			return !found
		})
		return found
	case *ast.CallExpr:
		if r, ok := ref(s.f, x.Fun); ok {
			return t.constructors[r] != nil
		}
	}
	return false
}

var durationUnits = map[string]int64{
	"Nanosecond": 1, "Microsecond": 1000, "Millisecond": 1000000,
	"Second": 1000000000, "Minute": 60000000000, "Hour": 3600000000000,
}

func (t *defaultTable) optionLiteral(fd *funcDecl) *ast.FuncLit {
	values := returnValues(fd)
	if len(values) != 1 {
		return nil
	}
	value := sourceExpr{f: fd.f, encl: fd.fd.Body, e: values[0]}
	for depth := 0; depth <= maxDepth; depth++ {
		switch x := value.e.(type) {
		case *ast.ParenExpr:
			value = value.with(x.X)
		case *ast.Ident:
			resolved, ok := value.local(x)
			if !ok {
				return nil
			}
			value = resolved
		case *ast.CallExpr:
			pk := t.packages[dirPath(value.f.dir)]
			name, ok := unwrapCallee(x.Fun).(*ast.Ident)
			if !ok || pk == nil || pk.types[name.Name] == nil || name.Obj != nil && name.Obj.Kind != ast.Typ || len(x.Args) != 1 {
				return nil
			}
			value = value.with(x.Args[0])
		case *ast.FuncLit:
			return x
		default:
			return nil
		}
	}
	return nil
}

type optionWriteSet struct {
	fields map[string]bool
	opaque bool
}

func (t *defaultTable) optionWrites(literal *ast.FuncLit) (map[string]bool, bool) {
	if effects, ok := t.closureWrites[literal]; ok {
		return effects.fields, effects.opaque
	}
	writes := map[string]bool{}
	if len(literal.Type.Params.List) != 1 || len(literal.Type.Params.List[0].Names) != 1 {
		return writes, true
	}
	parameter := literal.Type.Params.List[0].Names[0].Obj
	allowed := map[*ast.Ident]bool{}
	opaque := false
	ast.Inspect(literal.Body, func(n ast.Node) bool {
		if assign, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range assign.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Obj == parameter {
						allowed[id] = true
						writes[sel.Sel.Name] = true
					}
				}
			}
		}
		if id, ok := n.(*ast.Ident); ok && id.Obj == parameter && !allowed[id] {
			opaque = true
		}
		return true
	})
	if t.closureWrites == nil {
		t.closureWrites = map[*ast.FuncLit]optionWriteSet{}
	}
	t.closureWrites[literal] = optionWriteSet{fields: writes, opaque: opaque}
	return writes, opaque
}

func (w *optionWalk) optionEffects(s sourceExpr, literal *ast.FuncLit) {
	writes, opaque := w.t.optionWrites(literal)
	if opaque || w.span == jsWait {
		w.policyUnknown(s)
		return
	}
	fact := policyFact{kind: stateUnseen, source: sourceText(s)}
	for i := 0; i <= len(w.span.setters); i++ {
		setter := funcRef{busPath, "WithFallbackWaitUntil"}
		if i < len(w.span.setters) {
			setter = w.span.setters[i]
		}
		if setter == withClock && w.span == requestWait {
			continue
		}
		fd := w.t.funcs[setter]
		if fd == nil {
			continue
		}
		effects := w.t.optionLiteral(fd)
		if effects == nil {
			w.policyUnknown(s)
			return
		}
		fields, unknown := w.t.optionWrites(effects)
		if unknown {
			w.policyUnknown(s)
			return
		}
		for field := range fields {
			if !writes[field] {
				continue
			}
			switch {
			case setter == withClock:
				w.clock = fact
			case setter == (funcRef{busPath, "WithFallbackWaitUntil"}):
				w.fallback = fact
			default:
				w.selected = fact
			}
		}
	}
}

func positivePolicyGuard(condition, returned ast.Expr) bool {
	negated := false
	for {
		switch x := condition.(type) {
		case *ast.ParenExpr:
			condition = x.X
		case *ast.UnaryExpr:
			if x.Op != token.NOT {
				return false
			}
			negated = !negated
			condition = x.X
		default:
			goto comparison
		}
	}
comparison:
	test, ok := condition.(*ast.BinaryExpr)
	if !ok {
		return false
	}
	left, right, op := ast.Unparen(test.X), ast.Unparen(test.Y), test.Op
	if zero, ok := left.(*ast.BasicLit); ok && zero.Kind == token.INT && zero.Value == "0" {
		left, right = right, left
		switch op {
		case token.LSS:
			op = token.GTR
		case token.GEQ:
			op = token.LEQ
		default:
			if op != token.EQL && op != token.NEQ {
				return false
			}
		}
	}
	zero, ok := right.(*ast.BasicLit)
	if !ok || zero.Kind != token.INT || zero.Value != "0" {
		return false
	}
	if negated {
		switch op {
		case token.EQL:
			op = token.NEQ
		case token.LEQ:
			op = token.GTR
		default:
			return false
		}
	}
	if op != token.GTR && op != token.NEQ {
		return false
	}
	name, ok := left.(*ast.Ident)
	result, same := ast.Unparen(returned).(*ast.Ident)
	return ok && same && name.Obj != nil && name.Obj == result.Obj
}

func returnsDuration(fd *funcDecl) bool {
	results := fd.fd.Type.Results
	return results != nil && len(results.List) == 1 && isDuration(results.List[0].Type)
}

func nonzeroDate(s sourceExpr) bool {
	call := s.e.(*ast.CallExpr)
	if len(call.Args) != 8 {
		return false
	}
	bounds := [][2]int{{2, 9999}, {1, 12}, {1, 28}, {0, 23}, {0, 59}, {0, 59}, {0, 999999999}}
	for i, bound := range bounds {
		lit, ok := call.Args[i].(*ast.BasicLit)
		if !ok || lit.Kind != token.INT {
			return false
		}
		value, err := strconv.Atoi(lit.Value)
		if err != nil || value < bound[0] || value > bound[1] {
			return false
		}
	}
	r, ok := ref(s.f, call.Args[7])
	return ok && r == (funcRef{"time", "UTC"})
}

func (w *optionWalk) constructorUnknown(s sourceExpr) {
	w.policyUnknown(s)
	w.retained = w.selected
}

func policyFieldUnchanged(s sourceExpr, field string) bool {
	id, ok := s.e.(*ast.Ident)
	if !ok || id.Obj == nil || s.encl == nil {
		return true
	}
	unchanged := true
	ast.Inspect(s.encl, func(n ast.Node) bool {
		if n == nil || !unchanged {
			return false
		}
		if n.Pos() >= s.e.Pos() && n != s.encl {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if x.End() >= s.e.Pos() {
				return false
			}
			for _, lhs := range x.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == field {
					if base, ok := sel.X.(*ast.Ident); ok && base.Obj == id.Obj {
						unchanged = false
					}
				}
				if name, ok := lhs.(*ast.Ident); ok && name.Obj == id.Obj && x != id.Obj.Decl {
					unchanged = false
				}
			}
		}
		return unchanged
	})
	return unchanged
}

func policyProjectionTerminal(s sourceExpr) bool {
	switch x := s.e.(type) {
	case *ast.Ident:
		return x.Obj == nil || x.Obj.Kind == ast.Con
	case *ast.CallExpr:
		id, ok := unwrapCallee(x.Fun).(*ast.Ident)
		return ok && id.Obj == nil && (id.Name == "max" || id.Name == "min")
	case *ast.SelectorExpr:
		return true
	}
	return false
}
