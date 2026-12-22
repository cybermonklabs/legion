package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// programs are the commands whose builds -jsapi reads, by the module path of the root: Envoy's
// listener, Dispatch and intake receiver, and Legion's daemon.
var programs = map[string][]string{
	"github.com/sjawhar/envoy":         {"./cmd/listener", "./cmd/dispatch", "./cmd/intake-receiver"},
	"github.com/sjawhar/legion/daemon": {"./cmd/legion"},
}

// jsapiSeeds are the methods every JetStream API request of nats.go is sent through, its legacy
// JetStream context's and its jetstream package's, and the Stop of each of its two key-value
// watchers: the JS set grows from them as the REQ set grows from requestSeeds. A watcher's Stop
// unsubscribes the ordered consumer nats.go made for the watch, which deletes that consumer with a
// CONSUMER.DELETE and answers its error, through the Unsubscribe the set leaves out (jsapiLeftOut).
var jsapiSeeds = []seed{
	{natsModule, "js", "apiRequestWithContext"},
	{natsModule + "/jetstream", "jetStream", "apiRequest"},
	{natsModule, "watcher", "Stop"},
	{natsModule + "/jetstream", "watcher", "Stop"},
}

// jsapiLeftOut are the methods of nats.go that the JS set leaves out, so that nothing joins it
// through them either. The pulls, as it leaves out the publishes: an answer to a pull is messages,
// and the API request that a pull of an ordered consumer sends, its consumer's create again when
// it resets, is nats.go's own. And a subscription's Unsubscribe: it deletes a consumer only for a
// subscription whose consumer nats.go made itself, and each request of nats.go unsubscribes its
// own reply subscription, so through it every request and every publish would join; the
// key-value watchers' Stop, whose subscription is always one such, are seeds instead.
var jsapiLeftOut = []string{
	keyOf(natsModule, "Subscription", "Fetch"),
	keyOf(natsModule, "Subscription", "FetchBatch"),
	keyOf(natsModule+"/jetstream", "Consumer", "Fetch"),
	keyOf(natsModule+"/jetstream", "Consumer", "FetchBytes"),
	keyOf(natsModule+"/jetstream", "Consumer", "FetchNoWait"),
	keyOf(natsModule+"/jetstream", "Consumer", "Next"),
	keyOf(natsModule+"/jetstream", "Consumer", "Messages"),
	keyOf(natsModule+"/jetstream", "Consumer", "Consume"),
	keyOf(natsModule+"/jetstream", "MessagesContext", "Next"),
	keyOf(natsModule, "Subscription", "Unsubscribe"),
}

// eventlinePackage is the package of the line helpers, APIError and APIErrorCode, whose calls
// -jsapi pairs with the sites.
const eventlinePackage = "github.com/sjawhar/envoy/eventline"

var lineHelpers = []string{"APIError", "APIErrorCode"}

// jsapiPrefix is how the subject of every JetStream API request starts.
const jsapiPrefix = "$JS.API."

//go:embed jsapi-exceptions.txt
var jsapiExceptions string

// exception is a site that -jsapi's exceptions name: its package's import path, and its function
// and callee as SITE lines print them.
type exception struct{ pkg, function, callee string }

// candidate is a use of a function or a method, outside a request helper's or a wrapper's own
// body, that can be a site: one of nats.go, of a request helper, of a wrapper's method called by
// its name or of an interface of the module, or a call handed a JetStream API subject. Which are
// sites waits for the sets.
type candidate struct {
	site
	pkg, function string
	// key is the callee's key (funcKey), and name the callee as SITE lines print it.
	key, name string
	// helper is whether the callee is a request helper or a wrapper's method, iface whether it is
	// a method of an interface of the module, and raw whether the use is a call handed a JetStream
	// API subject.
	helper, iface, raw bool
}

// lineCall is a call of a line helper, and the caller it names when that is a constant. inner is
// whether it is in a request helper's or a wrapper's own body, which holds no site.
type lineCall struct {
	site
	pkg, function, helper, caller string
	constant, inner               bool
}

// untracedCall is a call in pkg's function whose callee, by key, is handed a subject the census
// cannot read.
type untracedCall struct {
	pkg, function, key string
}

// moduleCalls is what -jsapi reads of the module's packages that the programs build.
type moduleCalls struct {
	// packages are their import paths.
	packages map[string]bool
	// exceptions are the sites the exceptions name, each with its reason.
	exceptions map[exception]string
	// joins are, for each function or method of the module, the functions and methods of the
	// module or of nats.go whose membership of a set makes it a member: those its body calls and
	// waits on, as waitedCalls reads waiting, and the methods of nats.go, request helpers,
	// wrappers' methods and methods of an interface of the module that it takes as values there,
	// which what it hands them to calls; a call the exceptions name is none, its answer being no
	// answer its caller gets. A method of an interface joins through its implementations.
	joins map[string][]string
	// raw are, for each function or method of the module, the callees of the calls its body waits
	// on that are handed a JetStream API subject: it sends one when such a callee sends a request.
	raw map[string][]string
	// helpers are the request helpers and the wrappers' methods, whose bodies hold no site, and
	// interfaces the methods its interfaces declare.
	helpers, interfaces map[string]bool
	// subjects are the functions of the module whose every answer is a JetStream API subject, each
	// with how all its answers start.
	subjects   map[string]string
	candidates []candidate
	lines      []lineCall
	// anonymous are the methods of the module's interface types that no type declaration names,
	// such as a struct field's, by key, which reach a request through their implementations as a
	// named interface's do.
	anonymous map[string]*types.Func
	// untraced are the calls, outside a request helper's or a wrapper's own body, that hand a
	// callee a subject the census cannot read: one that can start with $JS.API. as far as its
	// function's source shows it, and need not.
	untraced []untracedCall
	// kept and files count the packages the patterns name, and their non-test files.
	kept, files int
}

// jsapi writes -jsapi's lines for the packages the module's programs build that the patterns
// name: SITE for each site; for each site whose function makes no line helper call that names
// it, EXCEPTED with the reason when the exceptions name it, and MISSING otherwise; INNER for each
// line helper call in a request helper's or a wrapper's own body that names that body's
// function, which handles an answer no caller of it gets; UNTRACED for each that names its own
// function, which has no site and hands a request a subject the census cannot read; and STRAY
// for each other line helper call that names no function of a site. It returns 1 when it writes
// a MISSING or a STRAY line.
func (c *census) jsapi(o options, stdout, stderr io.Writer) int {
	kept := c.matching(o.patterns)
	var requests, jsRequests map[string]string
	if calls := c.natsCalls(); calls != nil {
		requests = calls.grow(c, "REQ set", requestSeeds, nil)
		jsRequests = calls.grow(c, "JS set", jsapiSeeds, jsapiLeftOut)
	}
	m := &moduleCalls{
		packages:   map[string]bool{},
		exceptions: c.exceptionsOf(o.exceptions),
		joins:      map[string][]string{},
		raw:        map[string][]string{},
		helpers:    map[string]bool{},
		interfaces: map[string]bool{},
		subjects:   map[string]string{},
		anonymous:  map[string]*types.Func{},
	}
	for _, p := range c.packages {
		m.packages[p.ImportPath] = true
	}
	world := c.newWorld(c.fset, nil)
	sources := map[string]*types.Package{}
	for _, p := range c.dependencyOrder() {
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, sources))
		if checked == nil || checked.pkg == nil {
			continue
		}
		sources[p.ImportPath] = checked.pkg
		m.read(c, checked, kept == nil || kept[p.ImportPath])
	}
	switch {
	case kept != nil && m.kept == 0:
		c.unknownf("%s: the patterns name no package that %s build", strings.Join(o.patterns, " "), strings.Join(programs[c.module], ", "))
	case m.files == 0:
		c.unknownf("scanned no non-test file")
	}
	m.implementations(c, world, sources)

	// A request helper or a method of an interface sends an API request when its body, or an
	// implementation, makes one through the bodies of helpers and wrappers and the implementations
	// of interfaces alone, which hold no site: any other function of the module that it reaches
	// holds the sites of its own requests and writes their lines, and a second site would write a
	// second line for one answer.
	isRequest := func(k string) bool { _, ok := requests[k]; return ok }
	isJSRequest := func(k string) bool { _, ok := jsRequests[k]; return ok }
	sendsRequest := m.grow(isRequest, nil, nil)
	sends := func(k string) bool { return isRequest(k) || sendsRequest[k] }
	carriers := maps.Clone(m.helpers)
	maps.Copy(carriers, m.interfaces)
	makes := m.grow(isJSRequest, sends, carriers)
	type function struct{ pkg, name string }
	var sites []candidate
	sited := map[function]bool{}
	for _, s := range m.candidates {
		if isJSRequest(s.key) || (s.helper || s.iface) && makes[s.key] || s.raw && sends(s.key) {
			sites = append(sites, s)
			sited[function{s.pkg, s.function}] = true
		}
	}
	// A function that hands a request a subject the census cannot read may send a JetStream API
	// request that is no site, so its line helper call that names it is no stray.
	untraced := map[function]bool{}
	for _, call := range m.untraced {
		if sends(call.key) {
			untraced[function{call.pkg, call.function}] = true
		}
	}
	written := map[function]bool{}
	var inner, unread, stray []site
	for _, l := range m.lines {
		caller := "nonconstant"
		if l.constant {
			caller = strconv.Quote(l.caller)
		}
		at := fmt.Sprintf("%s:%d %s %s %s", l.file, l.line, l.function, l.helper, caller)
		named, f := l.constant && l.caller == l.function, function{l.pkg, l.function}
		switch {
		case named && l.inner:
			inner = append(inner, site{file: l.file, line: l.line, text: "INNER " + at})
		case named && sited[f]:
			written[f] = true
		case named && untraced[f]:
			unread = append(unread, site{file: l.file, line: l.line, text: "UNTRACED " + at})
		default:
			stray = append(stray, site{file: l.file, line: l.line, text: "STRAY " + at})
		}
	}
	var lines, excepted, missing []site
	for _, s := range sites {
		at := fmt.Sprintf("%s:%d %s %s", s.file, s.line, s.function, s.name)
		lines = append(lines, site{file: s.file, line: s.line, text: "SITE " + at})
		if written[function{s.pkg, s.function}] {
			continue
		}
		if reason, ok := m.exceptions[exception{s.pkg, s.function, s.name}]; ok {
			excepted = append(excepted, site{file: s.file, line: s.line, text: "EXCEPTED " + at + " " + reason})
			continue
		}
		missing = append(missing, site{file: s.file, line: s.line, text: "MISSING " + at})
	}
	for _, group := range [][]site{lines, excepted, inner, unread, missing, stray} {
		writeSites(stdout, group)
	}
	_, _ = fmt.Fprintf(stderr, "census: %d SITE, %d EXCEPTED, %d INNER, %d UNTRACED, %d MISSING and %d STRAY lines in %d non-test files of %d packages of %s that %s build\n",
		len(lines), len(excepted), len(inner), len(unread), len(missing), len(stray), m.files, m.kept, c.module, strings.Join(programs[c.module], ", "))
	if len(missing)+len(stray) > 0 {
		return 1
	}
	return 0
}

// loadPrograms reads the root's module path, then lists the packages its programs build (list),
// the module's own among them.
func (c *census) loadPrograms() {
	module, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = module
	commands, ok := programs[module]
	if !ok {
		c.unknownf("%s: the module builds none of the programs -jsapi reads", module)
		return
	}
	c.dependencies = true
	c.list(append([]string{"list", "-e", "-deps", "-export", "-json=" + listFields}, commands...), nil)
}

// matching is the set of import paths that go list names for patterns in the root; nil for no
// pattern, which keeps every package.
func (c *census) matching(patterns []string) map[string]bool {
	if len(patterns) == 0 {
		return nil
	}
	args := append([]string{"list", "-e", "-json=ImportPath,Error"}, patterns...)
	command := exec.Command("go", args...)
	command.Dir = c.root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		c.unknownf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	kept := map[string]bool{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			c.unknownf("go %s: read its answer: %v", strings.Join(args, " "), err)
			break
		}
		if p.Error != nil {
			c.unknownf("%s: %s", p.ImportPath, p.Error.Err)
		}
		kept[p.ImportPath] = true
	}
	return kept
}

// exceptionsOf reads -jsapi's exceptions from the file name names, or from jsapi-exceptions.txt
// for "". Each line but a blank one and a comment (#) is one exception: the import path of a
// package, a function and a callee as SITE lines name them, and the reason, the rest of the line.
func (c *census) exceptionsOf(name string) map[exception]string {
	text, source := jsapiExceptions, "jsapi-exceptions.txt"
	if name != "" {
		content, err := os.ReadFile(name)
		if err != nil {
			c.unknownf("%v", err)
			return nil
		}
		text, source = string(content), name
	}
	exceptions := map[exception]string{}
	for n, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			c.unknownf("%s:%d: an exception names a package's import path, a function, a callee and a reason: %s", source, n+1, line)
			continue
		}
		exceptions[exception{fields[0], fields[1], fields[2]}] = strings.Join(fields[3:], " ")
	}
	return exceptions
}

// dependencyOrder is the module's packages, each after the module's packages it imports, so each
// can be checked over the others' sources.
func (c *census) dependencyOrder() []*listedPackage {
	byPath := map[string]*listedPackage{}
	for _, p := range c.packages {
		byPath[p.ImportPath] = p
	}
	var order []*listedPackage
	done := map[string]bool{}
	var visit func(p *listedPackage)
	visit = func(p *listedPackage) {
		if done[p.ImportPath] {
			return
		}
		done[p.ImportPath] = true
		for _, path := range p.Imports {
			if mapped, ok := p.ImportMap[path]; ok {
				path = mapped
			}
			if imported := byPath[path]; imported != nil {
				visit(imported)
			}
		}
		order = append(order, p)
	}
	for _, p := range c.packages {
		visit(p)
	}
	return order
}

// read adds checked's functions to m's joins, raw and subjects and, when keep, the candidates and
// the line helper calls of its non-test files.
func (m *moduleCalls) read(c *census, checked *checked, keep bool) {
	assigned := map[ast.Decl]map[*types.Var][]ast.Expr{}
	for _, file := range checked.files {
		for _, decl := range file.Decls {
			assigned[decl] = assignments(checked.info, decl)
		}
	}
	m.readSubjects(checked, assigned)
	if keep {
		m.kept++
		m.files += len(checked.files)
	}
	path := checked.pkg.Path()
	for _, file := range checked.files {
		for _, decl := range file.Decls {
			function, key := "init", ""
			var own, helperBody bool
			if decl, ok := decl.(*ast.FuncDecl); ok {
				if decl.Body == nil {
					continue
				}
				function = declName(decl)
				if fn, ok := checked.info.Defs[decl.Name].(*types.Func); ok {
					key = funcKey(fn)
					if own = helperOf(fn) != nil || isWrapperMethod(fn); own {
						m.helpers[key] = true
					}
					helperBody = isLineHelper(fn)
				}
			}
			subject := func(expr ast.Expr) bool {
				text, _ := m.leading(checked.info, assigned[decl], expr, nil)
				return strings.HasPrefix(text, jsapiPrefix)
			}
			if key != "" {
				called := map[*ast.Ident]bool{}
				excepted := func(fn *types.Func) bool {
					if fn.Pkg() == nil {
						return false
					}
					_, ok := m.exceptions[exception{path, function, calleeName(fn)}]
					return ok
				}
				waited(decl, func(node ast.Node) {
					switch node := node.(type) {
					case *ast.CallExpr:
						callee, name := calleeOf(checked.info, node)
						if callee == nil {
							break
						}
						called[name] = true
						if !excepted(callee) && slices.ContainsFunc(node.Args, subject) {
							m.raw[key] = append(m.raw[key], funcKey(callee))
						}
					case *ast.Ident:
						fn, ok := checked.info.Uses[node].(*types.Func)
						if !ok || !m.reads(fn) || excepted(fn) {
							break
						}
						m.noteAnonymous(fn)
						if called[node] || isNats(fn) || helperOf(fn) != nil || isWrapperMethod(fn) || m.isInterfaceMethod(fn) {
							m.joins[key] = append(m.joins[key], funcKey(fn))
						}
					}
				})
			}
			if !keep {
				continue
			}
			raw := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					callee, name := calleeOf(checked.info, node)
					switch {
					case callee == nil:
					case isLineHelper(callee):
						if !helperBody && len(node.Args) > 0 {
							caller, constant := constantString(checked.info, node.Args[0])
							file, line := c.position(checked.fset, name.Pos())
							m.lines = append(m.lines, lineCall{site: site{file: file, line: line}, pkg: path, function: function, helper: calleeName(callee), caller: caller, constant: constant, inner: own})
						}
					case slices.ContainsFunc(node.Args, subject):
						raw[name] = true
					case !own && m.untracedSubject(checked.info, assigned[decl], callee, node.Args):
						m.untraced = append(m.untraced, untracedCall{path, function, funcKey(callee)})
					}
				case *ast.Ident:
					fn, ok := checked.info.Uses[node].(*types.Func)
					if ok {
						m.noteAnonymous(fn)
					}
					if own || !ok {
						break
					}
					s := candidate{pkg: path, function: function, key: funcKey(fn), helper: helperOf(fn) != nil || isWrapperMethod(fn), iface: m.isInterfaceMethod(fn), raw: raw[node]}
					if !isNats(fn) && !s.helper && !s.iface && !s.raw {
						break
					}
					s.file, s.line = c.position(checked.fset, node.Pos())
					s.name = calleeName(fn)
					m.candidates = append(m.candidates, s)
				}
				return true
			})
		}
	}
}

// reads reports whether fn is of the module or of nats.go, the functions m's sets hold.
func (m *moduleCalls) reads(fn *types.Func) bool {
	return isNats(fn) || fn.Pkg() != nil && m.packages[fn.Pkg().Path()]
}

// isInterfaceMethod reports whether fn is a method of an interface of the module.
func (m *moduleCalls) isInterfaceMethod(fn *types.Func) bool {
	recv := fn.Type().(*types.Signature).Recv()
	return recv != nil && fn.Pkg() != nil && m.packages[fn.Pkg().Path()] && types.IsInterface(recv.Type())
}

// noteAnonymous adds fn to m.anonymous when it is a method of an interface type of the module that
// no type declaration names.
func (m *moduleCalls) noteAnonymous(fn *types.Func) {
	if !m.isInterfaceMethod(fn) {
		return
	}
	if _, named := types.Unalias(fn.Type().(*types.Signature).Recv().Type()).(*types.Named); !named {
		m.anonymous[funcKey(fn)] = fn
	}
}

// untracedSubject reports whether args hand callee, as a subject (a string or a nats.Msg), a
// value the census cannot read: one whose start, as far as its function's source shows it, can
// still be $JS.API. and is not all of it.
func (m *moduleCalls) untracedSubject(info *types.Info, assigned map[*types.Var][]ast.Expr, callee *types.Func, args []ast.Expr) bool {
	sig := callee.Type().(*types.Signature)
	for i, arg := range args {
		if t := paramType(sig, i); t == nil || !isSubjectType(t) {
			continue
		}
		if text, whole := m.leading(info, assigned, arg, nil); !whole && strings.HasPrefix(jsapiPrefix, text) {
			return true
		}
	}
	return false
}

// isLineHelper reports whether fn is one of eventline's line helpers.
func isLineHelper(fn *types.Func) bool {
	return fn.Pkg() != nil && fn.Pkg().Path() == eventlinePackage && fn.Type().(*types.Signature).Recv() == nil && slices.Contains(lineHelpers, fn.Name())
}

// readSubjects adds to m.subjects each function of checked whose first result is a string that
// is a JetStream API subject at each of its returns, until no more join, since one can answer
// another's. A return of a function whose last result is an error, that answers an error other
// than the nil literal, answers its error's path: its subject is to be "", which a caller that
// sends only where the error is nil never sends.
func (m *moduleCalls) readSubjects(checked *checked, assigned map[ast.Decl]map[*types.Var][]ast.Expr) {
	type answering struct {
		key  string
		decl *ast.FuncDecl
		// errs is whether the function's last result is an error.
		errs bool
	}
	var funcs []answering
	for _, file := range checked.files {
		for _, decl := range file.Decls {
			decl, ok := decl.(*ast.FuncDecl)
			if !ok || decl.Body == nil {
				continue
			}
			fn, ok := checked.info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			if results := fn.Type().(*types.Signature).Results(); results.Len() > 0 && isString(results.At(0).Type()) {
				errs := results.Len() > 1 && types.Identical(results.At(results.Len()-1).Type(), types.Universe.Lookup("error").Type())
				funcs = append(funcs, answering{funcKey(fn), decl, errs})
			}
		}
	}
	for grew := true; grew; {
		grew = false
		for _, f := range funcs {
			if _, ok := m.subjects[f.key]; ok {
				continue
			}
			var answers []string
			all := true
			ast.Inspect(f.decl.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncLit:
					return false
				case *ast.ReturnStmt:
					switch {
					case len(node.Results) == 0:
						all = false
						return false
					case f.errs && len(node.Results) > 1 && !isNil(checked.info, node.Results[len(node.Results)-1]):
						if text, ok := constantString(checked.info, node.Results[0]); !ok || text != "" {
							all = false
						}
						return true
					}
					text, _ := m.leading(checked.info, assigned[f.decl], node.Results[0], nil)
					answers = append(answers, text)
				}
				return true
			})
			if text := commonPrefix(answers); all && len(answers) > 0 && strings.HasPrefix(text, jsapiPrefix) {
				m.subjects[f.key], grew = text, true
			}
		}
	}
}

// leading is how every value of expr starts, as far as the function's source shows it, and
// whether that is all of it: a string constant, a concatenation, a variable declared in the
// function (assigned) as each of its values starts, fmt.Sprintf's format up to its first verb, a
// call of a function of the module that answers a JetStream API subject (subjects), and the
// subject of a nats.go Msg that its literal or nats.NewMsg builds, the pointer to one included.
func (m *moduleCalls) leading(info *types.Info, assigned map[*types.Var][]ast.Expr, expr ast.Expr, seen map[*types.Var]bool) (string, bool) {
	if text, ok := constantString(info, expr); ok {
		return text, true
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		v, ok := info.Uses[expr].(*types.Var)
		values := assigned[v]
		if !ok || len(values) == 0 || seen[v] || slices.Contains(values, nil) {
			return "", false
		}
		if seen == nil {
			seen = map[*types.Var]bool{}
		}
		seen[v] = true
		defer delete(seen, v)
		var texts []string
		whole := true
		for _, value := range values {
			text, all := m.leading(info, assigned, value, seen)
			texts, whole = append(texts, text), whole && all
		}
		text := commonPrefix(texts)
		return text, whole && len(slices.Compact(texts)) == 1
	case *ast.BinaryExpr:
		if expr.Op != token.ADD {
			break
		}
		left, whole := m.leading(info, assigned, expr.X, seen)
		if !whole {
			return left, false
		}
		right, whole := m.leading(info, assigned, expr.Y, seen)
		return left + right, whole
	case *ast.UnaryExpr:
		if expr.Op == token.AND {
			return m.leading(info, assigned, expr.X, seen)
		}
	case *ast.CompositeLit:
		if !isNatsMsg(info, expr.Type) {
			break
		}
		for _, element := range expr.Elts {
			if field, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Subject" {
					return m.leading(info, assigned, field.Value, seen)
				}
			}
		}
	case *ast.CallExpr:
		callee, _ := calleeOf(info, expr)
		switch {
		case callee == nil || callee.Pkg() == nil:
		case callee.Pkg().Path() == "fmt" && callee.Name() == "Sprintf" && len(expr.Args) > 0:
			format, _ := m.leading(info, assigned, expr.Args[0], seen)
			if i := strings.IndexByte(format, '%'); i >= 0 {
				format = format[:i]
			}
			return format, false
		case callee.Pkg().Path() == natsModule && callee.Name() == "NewMsg" && len(expr.Args) > 0:
			return m.leading(info, assigned, expr.Args[0], seen)
		default:
			if text, ok := m.subjects[funcKey(callee)]; ok {
				return text, false
			}
		}
	}
	return "", false
}

// constantString is expr's value when it is a string constant.
func constantString(info *types.Info, expr ast.Expr) (string, bool) {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			return text, err == nil
		}
	case *ast.Ident:
		return constantValue(info.Uses[expr])
	case *ast.SelectorExpr:
		return constantValue(info.Uses[expr.Sel])
	case *ast.BinaryExpr:
		if expr.Op != token.ADD {
			break
		}
		left, ok := constantString(info, expr.X)
		if !ok {
			break
		}
		right, ok := constantString(info, expr.Y)
		return left + right, ok
	}
	return "", false
}

func constantValue(object types.Object) (string, bool) {
	if c, ok := object.(*types.Const); ok && c.Val().Kind() == constant.String {
		return constant.StringVal(c.Val()), true
	}
	return "", false
}

// isNatsMsg reports whether the type expression names nats.go's Msg.
func isNatsMsg(info *types.Info, expr ast.Expr) bool {
	var name *ast.Ident
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		name = expr
	case *ast.SelectorExpr:
		name = expr.Sel
	default:
		return false
	}
	typeName, ok := info.Uses[name].(*types.TypeName)
	return ok && typeName.Pkg() != nil && typeName.Pkg().Path() == natsModule && typeName.Name() == "Msg"
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// isNil reports whether expr is the nil literal.
func isNil(info *types.Info, expr ast.Expr) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := info.Uses[ident].(*types.Nil)
	return isNil
}

// isSubjectType reports whether t is a subject's type: a string, or nats.go's Msg or a pointer to
// one.
func isSubjectType(t types.Type) bool {
	if isString(t) {
		return true
	}
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == natsModule && named.Obj().Name() == "Msg"
}

// paramType is the type sig gives its argument at i, the element type of a variadic parameter's
// slice for its arguments; nil past its parameters.
func paramType(sig *types.Signature, i int) types.Type {
	params := sig.Params()
	switch n := params.Len(); {
	case sig.Variadic() && i >= n-1:
		if slice, ok := params.At(n - 1).Type().(*types.Slice); ok {
			return slice.Elem()
		}
		return nil
	case i < n:
		return params.At(i).Type()
	}
	return nil
}

// commonPrefix is how every one of texts starts; "" for none.
func commonPrefix(texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	prefix := texts[0]
	for _, text := range texts[1:] {
		i := 0
		for i < len(prefix) && i < len(text) && prefix[i] == text[i] {
			i++
		}
		prefix = prefix[:i]
	}
	return prefix
}

// assignments are the values that decl gives each variable it declares: a nil value for one it
// cannot read, such as one of the values a type assertion or a map index answers or a range's.
// The first variable a call that answers more than one value is assigned to is given the call,
// which reads as its first value; the others, nil. A concatenation onto a variable (+=) keeps how
// it starts, and a declaration with no value gives none; a variable declared outside decl, a
// parameter among them, has no entry, since its value is not decl's.
func assignments(info *types.Info, decl ast.Node) map[*types.Var][]ast.Expr {
	assigned := map[*types.Var][]ast.Expr{}
	assign := func(target ast.Expr, value ast.Expr) {
		ident, ok := ast.Unparen(target).(*ast.Ident)
		if !ok {
			return
		}
		if v, ok := info.Defs[ident].(*types.Var); ok {
			assigned[v] = append(assigned[v], value)
		} else if v, ok := info.Uses[ident].(*types.Var); ok {
			if _, declared := assigned[v]; declared {
				assigned[v] = append(assigned[v], value)
			}
		}
	}
	assignAll := func(targets []ast.Expr, values []ast.Expr) {
		if len(targets) == len(values) {
			for i := range targets {
				assign(targets[i], values[i])
			}
			return
		}
		var first ast.Expr
		if len(values) == 1 {
			if call, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok {
				first = call
			}
		}
		for i, target := range targets {
			if i == 0 {
				assign(target, first)
			} else {
				assign(target, nil)
			}
		}
	}
	ast.Inspect(decl, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.ADD_ASSIGN {
				assignAll(node.Lhs, node.Rhs)
			}
		case *ast.ValueSpec:
			if len(node.Values) == 0 {
				for _, name := range node.Names {
					if v, ok := info.Defs[name].(*types.Var); ok {
						assigned[v] = []ast.Expr{}
					}
				}
				break
			}
			targets := make([]ast.Expr, len(node.Names))
			for i, name := range node.Names {
				targets[i] = name
			}
			assignAll(targets, node.Values)
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				for _, target := range []ast.Expr{node.Key, node.Value} {
					if target != nil {
						assign(target, nil)
					}
				}
			}
		}
		return true
	})
	return assigned
}

// implementations joins each method an interface of the module declares to its implementations:
// the methods of that name of each type of the module, or of nats.go, that implements the
// interface, a pointer to it for a type that is no interface; and so each method of an interface
// type that no declaration names (anonymous). The module's types are those of its sources, which
// each package of it imports, and nats.go's those of its export data, which they import, so a type
// is the same in every package.
func (m *moduleCalls) implementations(c *census, world *world, sources map[string]*types.Package) {
	var named []*types.Named
	declared := func(pkg *types.Package) {
		scope := pkg.Scope()
		for _, name := range scope.Names() {
			if typeName, ok := scope.Lookup(name).(*types.TypeName); ok && !typeName.IsAlias() {
				if t, ok := typeName.Type().(*types.Named); ok && t.TypeParams().Len() == 0 {
					named = append(named, t)
				}
			}
		}
	}
	for _, pkg := range sources {
		declared(pkg)
	}
	module := len(named)
	for _, p := range c.nats {
		if pkg, err := world.gc.Import(p.ImportPath); err == nil {
			declared(pkg)
		}
	}
	byMethod := map[string][]types.Type{}
	for _, t := range named {
		var holder types.Type = t
		if !types.IsInterface(t) {
			holder = types.NewPointer(t)
		}
		set := types.NewMethodSet(holder)
		for i := range set.Len() {
			name := set.At(i).Obj().Name()
			byMethod[name] = append(byMethod[name], holder)
		}
	}
	for _, t := range named[:module] {
		iface, ok := t.Underlying().(*types.Interface)
		if !ok || iface.NumMethods() == 0 {
			continue
		}
		var own []*types.Func
		for i := range iface.NumMethods() {
			if method := iface.Method(i); method.Pkg() == t.Obj().Pkg() {
				if recv, _ := receiverOf(method); recv == t.Obj().Name() {
					own = append(own, method)
					m.interfaces[funcKey(method)] = true
				}
			}
		}
		if len(own) == 0 {
			continue
		}
		for _, holder := range byMethod[own[0].Name()] {
			if !types.Implements(holder, iface) {
				continue
			}
			for _, method := range own {
				object, _, _ := types.LookupFieldOrMethod(holder, false, method.Pkg(), method.Name())
				if implementation, ok := object.(*types.Func); ok && implementation != method {
					k := funcKey(method)
					m.joins[k] = append(m.joins[k], funcKey(implementation))
				}
			}
		}
	}
	for k, method := range m.anonymous {
		m.interfaces[k] = true
		iface := method.Type().(*types.Signature).Recv().Type().Underlying().(*types.Interface)
		for _, holder := range byMethod[method.Name()] {
			if !types.Implements(holder, iface) {
				continue
			}
			object, _, _ := types.LookupFieldOrMethod(holder, false, method.Pkg(), method.Name())
			if implementation, ok := object.(*types.Func); ok {
				m.joins[k] = append(m.joins[k], funcKey(implementation))
			}
		}
	}
}

// grow is the set of the module's functions and methods that join, through joins, a set whose
// members outside the module seed tells; with sends, it also holds each function whose body hands
// a JetStream API subject to a callee that sends tells sends a request. With within, only its
// functions join.
func (m *moduleCalls) grow(seed, sends func(key string) bool, within map[string]bool) map[string]bool {
	members := map[string]bool{}
	joins := func(k string) bool { return within == nil || within[k] }
	if sends != nil {
		for k, callees := range m.raw {
			if joins(k) && slices.ContainsFunc(callees, sends) {
				members[k] = true
			}
		}
	}
	member := func(k string) bool { return members[k] || seed(k) }
	for grew := true; grew; {
		grew = false
		for k, by := range m.joins {
			if !members[k] && joins(k) && slices.ContainsFunc(by, member) {
				members[k], grew = true, true
			}
		}
	}
	return members
}
