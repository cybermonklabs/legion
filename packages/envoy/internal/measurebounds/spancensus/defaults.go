package main

import (
	"bufio"
	"fmt"
	"go/ast"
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

// funcRef names a package-level function or type by its package's import
// path. A name of an external test package has the path of its directory
// with "_test" appended.
type funcRef struct{ path, name string }

func (r funcRef) String() string {
	pkg := path.Base(r.path)
	if r.path == natsPath {
		pkg = "nats"
	}
	return pkg + "." + r.name
}

// defaultSpan is a span an API arms when its caller sets nothing in its place.
// A nats.go span's value and at are the pinned version's. A bus span leaves
// them empty: its defaults are read at the commit, as the constants that the
// bus's functions reading field fall back to, or as the constant that no
// option sets. opt is the type of the options that the API takes.
type defaultSpan struct {
	id, name, value, at string
	field, constant     string
	opt                 funcRef
	setters             []funcRef
}

type defaultAPI struct {
	fn     funcRef
	method bool
	fixed  int
	spans  []*defaultSpan
}

func (a *defaultAPI) String() string {
	if a.method {
		return "(*nats.Conn)." + a.fn.name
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
		opt: busOption, setters: []funcRef{{busPath, "WithRequestWait"}}}
	startGuard = &defaultSpan{id: "D5", name: "startGuard", field: "startGuard",
		opt: busOption, setters: []funcRef{{busPath, "WithStartHangGuard"}, withClock}}
	bucketReadTimeout = &defaultSpan{id: "D5", name: "bucketReadTimeout", field: "bucketReadTimeout",
		opt: busOption, setters: []funcRef{{busPath, "WithBucketReadTimeout"}, withClock}}
	closeSettleBound = &defaultSpan{id: "D5", name: "closeSettleBound", field: "closeSettleBound",
		opt: busOption, setters: []funcRef{{busPath, "WithCloseSettleBound"}}}
	connectTimeout = &defaultSpan{id: "D5", name: "connectTimeout", constant: "connectTimeout"}

	busOption = funcRef{busPath, "ConnectOption"}
	withClock = funcRef{busPath, "WithClock"}
	busSpans  = []*defaultSpan{requestWait, startGuard, bucketReadTimeout, closeSettleBound, connectTimeout}
)

var defaultAPIs = []*defaultAPI{
	{fn: funcRef{natsPath, "JetStream"}, method: true, spans: []*defaultSpan{jsWait}},
	{fn: funcRef{natsPath, "Flush"}, method: true, spans: []*defaultSpan{flushTimeout}},
	{fn: funcRef{jetstreamPath, "New"}, fixed: 1, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{jetstreamPath, "NewWithAPIPrefix"}, fixed: 2, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{jetstreamPath, "NewWithDomain"}, fixed: 2, spans: []*defaultSpan{apiTimeout}},
	{fn: funcRef{natsPath, "Connect"}, fixed: 1, spans: []*defaultSpan{dialTimeout}},
	{fn: funcRef{busPath, "Connect"}, fixed: 1, spans: busSpans},
	{fn: funcRef{busPath, "ConnectOwningStream"}, fixed: 1, spans: busSpans},
	{fn: funcRef{busPath, "ConnectSessionConsumers"}, fixed: 3, spans: busSpans},
}

var defaultSpans = append([]*defaultSpan{jsWait, flushTimeout, apiTimeout, dialTimeout}, busSpans...)

type spanSource struct{ value, at string }

// defaultTable is what the commit adds to the fixed table: the bus's
// defaults, and the setters that the scope directories declare.
type defaultTable struct {
	funcs   map[funcRef]*funcDecl
	setters map[*defaultSpan]map[funcRef]*funcDecl
	sources map[*defaultSpan][]spanSource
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

// importPath is the path of the package that name denotes in f, or "".
func (f *srcFile) importPath(name string) string {
	if f.ast == nil {
		return ""
	}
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

// ref is the package-level name an expression spells: a bare identifier that
// go/parser resolves to nothing but a function or a type, in f's own package,
// or a selector on one of f's imports.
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
		sources: map[*defaultSpan][]spanSource{}}
	var bus *pkgIndex
	for _, d := range dirs {
		if dirPath(d) == busPath {
			bus = pkgs[d]
		}
		for _, list := range pkgs[d].funcs {
			for _, fd := range list {
				if fd.recv == "" && fd.fd.Body != nil {
					t.funcs[funcRef{fd.f.pkgPath(), fd.name}] = fd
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
	for _, s := range defaultSpans {
		switch {
		case s.field == "" && s.constant == "":
			t.sources[s] = []spanSource{{s.value, natsPath + "@" + natsVersion + "/" + s.at}}
			continue
		case bus == nil:
		case s.constant != "":
			if src, _, _, ok := bus.constSource(s.constant, bus.durationNames()); ok {
				t.sources[s] = []spanSource{src}
			}
		default:
			t.sources[s] = bus.fallbacks(s.field)
		}
		if len(t.sources[s]) == 0 {
			return nil, fmt.Errorf("no constant of %s that its span %s defaults to", busPath, s.name)
		}
	}
	return t, nil
}

// optionsAt is the position of fd's last parameter when it is ...opt, the
// first argument a call passes in it, or -1.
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

// returnsOption reports whether fd's one result is an option of type opt, or
// a slice of them.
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

// constSource is the source of a directory-level duration constant of the
// package's non-test files, and where it is declared.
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

// fallbacks are the directory-level duration constants that a function of
// the package's non-test files returns, passes to cmp.Or beside x.field, or
// assigns, when it reads x.field: what the client arms where no option set
// field.
func (pk *pkgIndex) fallbacks(field string) []spanSource {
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
		if f.scope || f.ast == nil {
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

func (pk *pkgIndex) hasMethod(name string) bool {
	for _, d := range pk.funcs[name] {
		if d.recv != "" {
			return true
		}
	}
	return false
}

func lookupAPI(r funcRef, method bool) *defaultAPI {
	for _, a := range defaultAPIs {
		if a.fn == r && a.method == method {
			return a
		}
	}
	return nil
}

// defaultCall is the API a call reaches and the position of the name that
// calls it.
func (pk *pkgIndex) defaultCall(f *srcFile, call *ast.CallExpr) (*defaultAPI, token.Pos) {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if r, ok := ref(f, fn); ok {
			return lookupAPI(r, false), fn.Pos()
		}
	case *ast.SelectorExpr:
		if r, ok := ref(f, fn); ok {
			return lookupAPI(r, false), fn.Sel.Pos()
		}
		a := lookupAPI(funcRef{natsPath, fn.Sel.Name}, true)
		if a == nil || pk.isPackage(fn.X) || a.spans[0] == flushTimeout && len(call.Args) > 0 {
			return nil, 0
		}
		if t := pk.typeOf(fn.X, 0); t != nil {
			if pk.natsType(t, 0) != "Conn" {
				return nil, 0
			}
			return a, fn.Sel.Pos()
		}
		if pk.hasMethod(fn.Sel.Name) {
			return nil, 0
		}
		for i, arg := range call.Args {
			if _, isCall := arg.(*ast.CallExpr); !isCall && (!call.Ellipsis.IsValid() || i != len(call.Args)-1) {
				return nil, 0
			}
		}
		return a, fn.Sel.Pos()
	}
	return nil, 0
}

func (pk *pkgIndex) defaultCalls(f *srcFile, t *defaultTable) []entry {
	var out []entry
	for _, decl := range f.ast.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			a, at := pk.defaultCall(f, call)
			if a == nil {
				return true
			}
			var opts []ast.Expr
			if len(call.Args) > a.fixed {
				opts = call.Args[a.fixed:]
			}
			var states []string
			for _, s := range a.spans {
				w := &optionWalk{pk: pk, t: t, f: f, encl: decl, setters: t.setters[s], opt: s.opt, visited: map[*ast.Object]bool{}}
				for i, o := range opts {
					if len(w.setters) > 0 {
						w.expr(o, call.Ellipsis.IsValid() && i == len(opts)-1)
					}
				}
				states = append(states, s.name+"="+w.state())
			}
			line := f.tf.Line(at)
			out = append(out, entry{file: f.path, line: line, kind: 2, col: f.tf.Position(at).Column,
				ids: a.spans[0].id, flag: strings.Join(states, ";"), text: clean(f.lines[line-1])})
			return true
		})
	}
	return out
}

// optionWalk reads the options that a call passes, for one default span: the
// first setter of the span among them, else the first option whose content
// the census cannot see.
type optionWalk struct {
	pk          *pkgIndex
	t           *defaultTable
	f           *srcFile
	encl        ast.Node
	setters     map[funcRef]*funcDecl
	opt         funcRef
	visited     map[*ast.Object]bool
	set, unseen string
}

func (w *optionWalk) state() string {
	switch {
	case w.set != "":
		return "set:" + w.set
	case w.unseen != "":
		return "unseen:" + w.unseen
	}
	return "left"
}

func (w *optionWalk) text(e ast.Node) string {
	return collapse(w.f.src[w.f.tf.Offset(e.Pos()):w.f.tf.Offset(e.End())])
}

func (w *optionWalk) see(e ast.Node) {
	if w.unseen == "" {
		w.unseen = w.text(e)
	}
}

// expr reads e: one option, or a list of them when list is set.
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

// ident follows a local to every value that its enclosing declaration
// assigns it. A parameter, a range variable or a package-level name is
// unseen.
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

// printDefaults prints the table: a line for each API and each default of
// each of its spans, then a line for each setter.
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
	for _, a := range defaultAPIs {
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

// natsPin is the version of nats.go that a go.mod requires, or "".
func natsPin(gomod []byte) string {
	for _, line := range strings.Split(string(gomod), "\n") {
		fs := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require"))
		if len(fs) >= 2 && fs[0] == natsPath {
			return fs[1]
		}
	}
	return ""
}
