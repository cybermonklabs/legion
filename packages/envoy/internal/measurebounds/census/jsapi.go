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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type programModule struct {
	dir, path string
	programs  []string
}

var programModules = []programModule{
	{"packages/envoy", "github.com/sjawhar/envoy", []string{"./cmd/listener", "./cmd/dispatch", "./cmd/intake-receiver"}},
	{"packages/daemon", "github.com/sjawhar/legion/daemon", []string{"./cmd/legion", "./cmd/legiond"}},
}

var jsapiSeeds = []seed{
	{natsModule, "js", "apiRequestWithContext"},
	{natsModule + "/jetstream", "jetStream", "apiRequest"},
	{natsModule, "watcher", "Stop"},
	{natsModule + "/jetstream", "watcher", "Stop"},
}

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

const eventlinePackage = "github.com/sjawhar/envoy/eventline"

var lineHelpers = []string{"APIError", "APIErrorCode"}

const jsapiPrefix = "$JS.API."

//go:embed jsapi-exceptions.txt
var jsapiExceptions string

type exception struct{ pkg, function, callee string }

type candidate struct {
	site
	pos                token.Pos
	arms               []branch
	exits              []exit
	pkg, function      string
	key, name          string
	helper, iface, raw bool
}

type branch struct{ statement, arm token.Pos }

type exit struct{ at, end token.Pos }

type lineCall struct {
	site
	pos                           token.Pos
	arms                          []branch
	pkg, function, helper, caller string
	constant, inner               bool
}

type untracedCall struct {
	pkg, function, key string
}

type moduleCalls struct {
	packages            map[string]bool
	exceptions          map[exception]string
	joins               map[string][]string
	raw                 map[string][]string
	helpers, interfaces map[string]bool
	subjects            map[string]string
	candidates          []candidate
	lines               []lineCall
	anonymous           map[string]*types.Func
	untraced            []untracedCall
	kept, files         int
}

type jsapiLines struct {
	sites, excepted, inner, untraced, missing, stray []site
}

func (l jsapiLines) write(w io.Writer) {
	for _, group := range [][]site{l.sites, l.excepted, l.inner, l.untraced, l.missing, l.stray} {
		writeSites(w, group)
	}
}

func (l jsapiLines) code() int {
	if len(l.missing)+len(l.stray) > 0 {
		return 1
	}
	return 0
}

func (c *census) jsapi(o options, stderr io.Writer) jsapiLines {
	c.loadPrograms(o.modules)
	if !c.loaded() {
		return jsapiLines{}
	}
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
		c.unknownf("%s: the patterns name no package that %s build", strings.Join(o.patterns, " "), strings.Join(c.programs, ", "))
	case m.files == 0:
		c.unknownf("scanned no non-test file")
	}
	m.implementations(c, world, sources)

	isRequest := func(k string) bool { _, ok := requests[k]; return ok }
	isJSRequest := func(k string) bool { _, ok := jsRequests[k]; return ok }
	sendsRequest := m.grow(isRequest, nil, nil)
	sends := func(k string) bool { return isRequest(k) || sendsRequest[k] }
	carriers := maps.Clone(m.helpers)
	maps.Copy(carriers, m.interfaces)
	makes := m.grow(isJSRequest, sends, carriers)
	type function struct{ pkg, name string }
	var sites []candidate
	siteAt := map[function][]candidate{}
	for _, s := range m.candidates {
		if isJSRequest(s.key) || (s.helper || s.iface) && makes[s.key] || s.raw && sends(s.key) {
			sites = append(sites, s)
			f := function{s.pkg, s.function}
			siteAt[f] = append(siteAt[f], s)
		}
	}
	untraced := map[function]bool{}
	for _, call := range m.untraced {
		if sends(call.key) {
			untraced[function{call.pkg, call.function}] = true
		}
	}
	lineAt := map[function][]lineCall{}
	var found jsapiLines
	for _, l := range m.lines {
		caller := "nonconstant"
		if l.constant {
			caller = strconv.Quote(l.caller)
		}
		at := fmt.Sprintf("%s:%d %s %s %s", l.file, l.line, l.function, l.helper, caller)
		named, f := l.constant && l.caller == l.function, function{l.pkg, l.function}
		switch {
		case named && l.inner:
			found.inner = append(found.inner, site{file: l.file, line: l.line, text: "INNER " + at})
		case named && len(siteAt[f]) > 0:
			lineAt[f] = append(lineAt[f], l)
		case named && untraced[f]:
			found.untraced = append(found.untraced, site{file: l.file, line: l.line, text: "UNTRACED " + at})
		default:
			found.stray = append(found.stray, site{file: l.file, line: l.line, text: "STRAY " + at})
		}
	}
	written := map[token.Pos]bool{}
	for f, at := range siteAt {
		followed(at, lineAt[f], written)
	}
	for _, s := range sites {
		at := fmt.Sprintf("%s:%d %s %s", s.file, s.line, s.function, s.name)
		found.sites = append(found.sites, site{file: s.file, line: s.line, text: "SITE " + at})
		if written[s.pos] {
			continue
		}
		if reason, ok := m.exceptions[exception{s.pkg, s.function, s.name}]; ok {
			found.excepted = append(found.excepted, site{file: s.file, line: s.line, text: "EXCEPTED " + at + " " + reason})
			continue
		}
		found.missing = append(found.missing, site{file: s.file, line: s.line, text: "MISSING " + at})
	}
	_, _ = fmt.Fprintf(stderr, "census: %d SITE, %d EXCEPTED, %d INNER, %d UNTRACED, %d MISSING and %d STRAY lines in %d non-test files of %d packages of %s that %s build\n",
		len(found.sites), len(found.excepted), len(found.inner), len(found.untraced), len(found.missing), len(found.stray), m.files, m.kept, c.module, strings.Join(c.programs, ", "))
	return found
}

func followed(sites []candidate, lines []lineCall, written map[token.Pos]bool) {
	var open []candidate
	for _, line := range lines {
		for len(sites) > 0 && sites[0].pos < line.pos {
			open, sites = append(open, sites[0]), sites[1:]
		}
		var covered []candidate
		for _, s := range slices.Backward(open) {
			if exclusive(s.arms, line.arms) || !s.reaches(line.pos) || slices.ContainsFunc(covered, func(c candidate) bool { return !exclusive(s.arms, c.arms) }) {
				continue
			}
			covered = append(covered, s)
			written[s.pos] = true
		}
		open = slices.DeleteFunc(open, func(s candidate) bool { return written[s.pos] })
	}
}

func (s *candidate) reaches(pos token.Pos) bool {
	return !slices.ContainsFunc(s.exits, func(e exit) bool { return e.at < pos && pos <= e.end })
}

func exclusive(a, b []branch) bool {
	for _, x := range a {
		for _, y := range b {
			if x.statement == y.statement && x.arm != y.arm {
				return true
			}
		}
	}
	return false
}

func armsOf(path []ast.Node) []branch {
	var arms []branch
	for i := 1; i < len(path); i++ {
		switch statement := path[i-1].(type) {
		case *ast.IfStmt:
			if path[i] == statement.Body || path[i] == statement.Else {
				arms = append(arms, branch{statement.Pos(), path[i].Pos()})
			}
		case *ast.BlockStmt:
			switch path[i].(type) {
			case *ast.CaseClause, *ast.CommClause:
				arms = append(arms, branch{statement.Pos(), path[i].Pos()})
			}
		}
	}
	return arms
}

func exitsOf(info *types.Info, path []ast.Node) []exit {
	var exits []exit
	scope := path[0]
	for i := 1; i < len(path); i++ {
		var list []ast.Stmt
		switch holder := path[i-1].(type) {
		case *ast.FuncLit:
			scope = holder
		case *ast.BlockStmt:
			list = holder.List
		case *ast.CaseClause:
			list = holder.Body
		case *ast.CommClause:
			list = holder.Body
		}
		at := slices.IndexFunc(list, func(s ast.Stmt) bool { return s == path[i] })
		if at < 0 {
			continue
		}
		for _, s := range list[at:] {
			if leaves(info, s) {
				exits = append(exits, exit{s.End(), scope.End()})
				break
			}
			if jumps(s) {
				break
			}
		}
	}
	return exits
}

func leaves(info *types.Info, s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
			if name, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
				builtin, ok := info.Uses[name].(*types.Builtin)
				return ok && builtin.Name() == "panic"
			}
		}
	}
	return false
}

func jumps(s ast.Stmt) bool {
	found := false
	ast.Inspect(s, func(node ast.Node) bool {
		switch node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			found = true
		}
		return !found
	})
	return found
}

func (c *census) loadPrograms(modules []programModule) {
	path, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = path
	i := slices.IndexFunc(modules, func(m programModule) bool { return m.path == path })
	if i < 0 {
		c.unknownf("%s: the module builds none of the programs -jsapi reads", path)
		return
	}
	c.programs = modules[i].programs
	c.dependencies = true
	if c.overlayFile != "" && !c.readOverlay() {
		return
	}
	c.list(slices.Concat([]string{"list", "-e", "-deps", "-export", "-json=" + listFields}, c.overlayFlags(), c.programs), nil)
}

func (c *census) readOverlay() bool {
	content, err := os.ReadFile(c.overlayFile)
	if err != nil {
		c.unknownf("%v", err)
		return false
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(content, &overlay); err != nil {
		c.unknownf("%s: %v", c.overlayFile, err)
		return false
	}
	c.replaced = map[string]string{}
	for file, replacement := range overlay.Replace {
		if !filepath.IsAbs(file) {
			file = filepath.Join(c.root, file)
		}
		if replacement != "" && !filepath.IsAbs(replacement) {
			replacement = filepath.Join(c.root, replacement)
		}
		c.replaced[filepath.Clean(file)] = replacement
	}
	return true
}

func (c *census) overlayFlags() []string {
	if c.overlayFile == "" {
		return nil
	}
	return []string{"-overlay=" + c.overlayFile}
}

func (c *census) matching(patterns []string) map[string]bool {
	if len(patterns) == 0 {
		return nil
	}
	args := slices.Concat([]string{"list", "-e", "-json=ImportPath,Error"}, c.overlayFlags(), patterns)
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
			var ancestors []ast.Node
			ast.Inspect(decl, func(node ast.Node) bool {
				if node == nil {
					ancestors = ancestors[:len(ancestors)-1]
					return true
				}
				ancestors = append(ancestors, node)
				switch node := node.(type) {
				case *ast.CallExpr:
					callee, name := calleeOf(checked.info, node)
					switch {
					case callee == nil:
					case isLineHelper(callee):
						if !helperBody && len(node.Args) > 0 {
							caller, constant := constantString(checked.info, node.Args[0])
							file, line := c.position(checked.fset, name.Pos())
							m.lines = append(m.lines, lineCall{site: site{file: file, line: line}, pos: node.End(), arms: armsOf(ancestors), pkg: path, function: function, helper: calleeName(callee), caller: caller, constant: constant, inner: own})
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
					s := candidate{pos: node.Pos(), pkg: path, function: function, key: funcKey(fn), helper: helperOf(fn) != nil || isWrapperMethod(fn), iface: m.isInterfaceMethod(fn), raw: raw[node]}
					if !isNats(fn) && !s.helper && !s.iface && !s.raw {
						break
					}
					s.file, s.line = c.position(checked.fset, node.Pos())
					s.name = calleeName(fn)
					s.arms = armsOf(ancestors)
					s.exits = exitsOf(checked.info, ancestors)
					m.candidates = append(m.candidates, s)
				}
				return true
			})
		}
	}
}

func (m *moduleCalls) reads(fn *types.Func) bool {
	return isNats(fn) || fn.Pkg() != nil && m.packages[fn.Pkg().Path()]
}

func (m *moduleCalls) isInterfaceMethod(fn *types.Func) bool {
	recv := fn.Type().(*types.Signature).Recv()
	return recv != nil && fn.Pkg() != nil && m.packages[fn.Pkg().Path()] && types.IsInterface(recv.Type())
}

func (m *moduleCalls) noteAnonymous(fn *types.Func) {
	if !m.isInterfaceMethod(fn) {
		return
	}
	if _, named := types.Unalias(fn.Type().(*types.Signature).Recv().Type()).(*types.Named); !named {
		m.anonymous[funcKey(fn)] = fn
	}
}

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

func isLineHelper(fn *types.Func) bool {
	return fn.Pkg() != nil && fn.Pkg().Path() == eventlinePackage && fn.Type().(*types.Signature).Recv() == nil && slices.Contains(lineHelpers, fn.Name())
}

func (m *moduleCalls) readSubjects(checked *checked, assigned map[ast.Decl]map[*types.Var][]ast.Expr) {
	type answering struct {
		key  string
		decl *ast.FuncDecl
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

func isNil(info *types.Info, expr ast.Expr) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := info.Uses[ident].(*types.Nil)
	return isNil
}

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
