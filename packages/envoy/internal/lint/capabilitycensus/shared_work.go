package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const (
	dispatchPrefix   = report.ModulePath + "/internal/dispatch/"
	singleflightPath = "golang.org/x/sync/singleflight"
)

var onceWrappers = []string{"OnceFunc", "OnceValue", "OnceValues"}

type sharedWork struct {
	pass    *analysis.Pass
	table   Census
	strips  map[string][]string
	decls   map[*types.Func]*ast.FuncDecl
	params  map[*ast.FuncDecl]map[*types.Var]bool
	parents map[*ast.BlockStmt]map[ast.Node]ast.Node
	clean   map[string]map[bound]bool
	cleared map[string]bool
}

type bound struct {
	scope    *ast.BlockStmt
	variable *types.Var
}

type input struct {
	bound
	how string
}

type target struct {
	literal    *ast.FuncLit
	fn         *types.Func
	receiver   ast.Expr
	unresolved ast.Expr
}

type sharedFault struct {
	at      token.Pos
	subject string
	message string
}

type sharedWorkFact struct {
	Faults []sharedFact
}

type sharedFact struct {
	Function, Subject, Message, Code string
	Site, Declared                   report.Site
}

func (*sharedWorkFact) AFact() {}

func (f *sharedWorkFact) String() string { return strconv.Itoa(len(f.Faults)) + " shared work faults" }

func sharedWorkFaults(pass *analysis.Pass, table Census) []sharedFact {
	path := pass.Pkg.Path()
	if len(table.RequestStrips) == 0 || !strings.HasPrefix(path, dispatchPrefix) && path != serverPath || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return nil
	}
	w := &sharedWork{pass: pass, table: table, strips: map[string][]string{}, decls: map[*types.Func]*ast.FuncDecl{},
		params: map[*ast.FuncDecl]map[*types.Var]bool{}, parents: map[*ast.BlockStmt]map[ast.Node]ast.Node{}, clean: map[string]map[bound]bool{},
		cleared: map[string]bool{}}
	for _, strip := range slices.Sorted(maps.Keys(table.RequestStrips)) {
		key := table.RequestStrips[strip]
		w.strips[key] = append(w.strips[key], strip)
		w.clean[key] = map[bound]bool{}
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if isTestFile(pass, file) {
			continue
		}
		files = append(files, file)
		for _, declared := range file.Decls {
			if decl, ok := declared.(*ast.FuncDecl); ok {
				if fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
					w.decls[fn] = decl
				}
			}
		}
	}
	w.stripFaults()
	var found []sharedFact
	for _, file := range files {
		for _, declared := range file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body == nil {
				continue
			}
			var faults []sharedFault
			called := map[ast.Expr]bool{}
			ast.Inspect(decl.Body, func(visited ast.Node) bool {
				switch x := visited.(type) {
				case *ast.CallExpr:
					called[ast.Unparen(x.Fun)] = true
					faults = append(faults, w.call(decl, x)...)
				case *ast.SelectorExpr:
					if !called[x] {
						faults = append(faults, w.runnerValue(x)...)
					}
				case *ast.GoStmt:
					faults = append(faults, w.check(decl, x.Call.Fun, x.Call.Args, x.Pos(), "started by a go statement", true)...)
				case *ast.SendStmt:
					faults = append(faults, w.hand(decl, x.Value, "sent on "+types.ExprString(x.Chan))...)
				case *ast.AssignStmt:
					if x.Tok != token.ASSIGN || len(x.Lhs) != len(x.Rhs) {
						break
					}
					for index, target := range x.Lhs {
						if !w.own(target) {
							faults = append(faults, w.hand(decl, x.Rhs[index], "stored in "+types.ExprString(target))...)
						}
					}
				}
				return true
			})
			if len(faults) == 0 {
				continue
			}
			name := pass.Pkg.Name() + "." + astread.FuncName(decl)
			code := declarationHash(pass.Fset, &ast.FuncDecl{Recv: decl.Recv, Name: decl.Name, Type: decl.Type, Body: decl.Body})
			declaredAt, _ := report.SiteOf(pass, decl.Pos())
			for _, fault := range faults {
				site, _ := report.SiteOf(pass, fault.at)
				found = append(found, sharedFact{Function: name, Subject: fault.subject, Message: fault.message, Code: code, Site: site,
					Declared: declaredAt})
			}
		}
	}
	if len(found) > 0 && path != apiPath {
		pass.ExportPackageFact(&sharedWorkFact{Faults: found})
	}
	return found
}

func (c *checker) scopedSharedWork(table Census, own []sharedFact) []finding {
	all := slices.Clone(own)
	for _, each := range c.pass.AllPackageFacts() {
		if held, ok := each.Fact.(*sharedWorkFact); ok && each.Package != c.pass.Pkg {
			all = append(all, held.Faults...)
		}
	}
	scope := c.installedScope()
	var faults []finding
	faulted := map[string]bool{}
	for _, each := range all {
		if !scope[each.Function] {
			continue
		}
		if entry, ok := table.UnsharedWork[each.Function]; ok {
			faulted[each.Function] = true
			if entry.Code == each.Code {
				continue
			}
			faults = append(faults, finding{site: each.Declared, check: checkStop, subject: each.Function, message: "its entry of Census.UnsharedWork " +
				"pins its code as " + entry.Code + ", and that code now hashes to " + each.Code + ": read again where the work it starts or hands " +
				"on can reach, and pin its hash where the entry's reason holds for it, or take the entry off"})
		}
		faults = append(faults, finding{site: each.Site, check: checkStop, subject: each.Subject, message: each.Message})
	}
	for _, name := range slices.Sorted(maps.Keys(table.UnsharedWork)) {
		if !faulted[name] {
			faults = append(faults, finding{check: checkStop, subject: name, message: "Census.UnsharedWork names it, and no fault of it is on " +
				"the walk of a route that installs a request's steps: take the entry off"})
		}
	}
	return faults
}

func (c *checker) installedScope() map[string]bool {
	installers := map[*node]bool{}
	var steps []*node
	for key, stores := range c.readParamStores() {
		if !slices.ContainsFunc(stores, c.scopedContextKey) {
			continue
		}
		for _, each := range c.callersOf(key.fn) {
			installers[each.fn] = true
			steps = append(steps, c.funcsOf(each.fn, c.paramArgument(each.fn, each.call, key.fn, key.param, key.param), false, true, map[any]bool{}).fns...)
		}
	}
	if len(installers) == 0 {
		return nil
	}
	installs := c.reachingAny(installers)
	layers := c.apiNode(routeLayersName)
	admitting := c.admittingRoutes()
	handlers := map[*routes.Declaration]*node{}
	for _, declared := range c.read.Declared {
		if declared.Handler != nil {
			handlers[declared.Declaration] = c.nodeOf(declared.Handler)
		}
	}
	var roots []*node
	for _, route := range c.read.Table.Routes() {
		handler := handlers[route.Declaration]
		if handler != nil && (installs[handler] || admitting[route.Name()] && layers != nil && installs[layers]) {
			roots = append(roots, handler)
		}
	}
	if len(roots) == 0 {
		return nil
	}
	if layers != nil {
		roots = append(roots, layers)
	}
	scope := map[string]bool{}
	reached := map[*node]bool{}
	queue := append(roots, steps...)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n == nil || reached[n] {
			continue
		}
		reached[n] = true
		scope[declaredName(n)] = true
		for _, each := range n.calls {
			queue = append(queue, each.walk...)
			for _, passed := range each.startup {
				queue = append(queue, passed.fns...)
			}
		}
		queue = append(queue, n.literals...)
	}
	return scope
}

func (c *checker) reachingAny(installers map[*node]bool) map[*node]bool {
	reaching := map[*node]bool{}
	var queue []*node
	for n := range installers {
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n == nil || reaching[n] {
			continue
		}
		reaching[n] = true
		for _, each := range c.callersOf(n) {
			if each.call != nil && each.call.goes {
				continue
			}
			queue = append(queue, each.fn)
		}
		if n.declaring != nil {
			queue = append(queue, n.declaring)
		}
		if n.fn != nil && n.fn.Declaring != nil {
			queue = append(queue, c.nodes[n.fn.Declaring])
		}
	}
	return reaching
}

func declaredName(n *node) string {
	for n.declaring != nil {
		n = n.declaring
	}
	if n.fn != nil {
		fn := n.fn
		for fn.Function.Name == "" && fn.Declaring != nil {
			fn = fn.Declaring
		}
		if fn.Function.Name != "" {
			return fn.Name
		}
	}
	return n.name
}

func runnerName(fn *types.Func) string {
	switch {
	case fn.Pkg() != nil && fn.Pkg().Path() == singleflightPath && (fn.Name() == "Do" || fn.Name() == "DoChan"):
		return "singleflight.Group." + fn.Name()
	case fn.FullName() == "(*sync.Once).Do":
		return "sync.Once.Do"
	}
	return ""
}

func (w *sharedWork) call(decl *ast.FuncDecl, c *ast.CallExpr) []sharedFault {
	fn := calledIn(w.pass.TypesInfo, c)
	if fn == nil || fn.Signature().Recv() == nil {
		return nil
	}
	var faults []sharedFault
	switch runner := runnerName(fn); runner {
	case "singleflight.Group.Do", "singleflight.Group.DoChan":
		for _, argument := range c.Args {
			if t := w.pass.TypesInfo.TypeOf(argument); t != nil {
				if _, isFunc := t.Underlying().(*types.Signature); isFunc {
					faults = append(faults, w.hand(decl, argument, "handed to "+runner+", which runs it once for every caller that joins its key")...)
				}
			}
		}
	case "sync.Once.Do":
		if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && len(c.Args) == 1 && !w.own(selector.X) {
			faults = append(faults, w.hand(decl, c.Args[0], "handed to sync.Once.Do on "+types.ExprString(selector.X)+", which is not the function's own")...)
		}
	}
	return faults
}

func (w *sharedWork) runnerValue(selector *ast.SelectorExpr) []sharedFault {
	selection, ok := w.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() == types.FieldVal {
		return nil
	}
	runner := runnerName(selection.Obj().(*types.Func))
	if runner == "" || runner == "sync.Once.Do" && selection.Kind() == types.MethodVal && w.own(selector.X) {
		return nil
	}
	var faults []sharedFault
	for _, key := range slices.Sorted(maps.Keys(w.strips)) {
		faults = append(faults, sharedFault{at: selector.Pos(), subject: key, message: "it takes " + runner + " as a value, " +
			types.ExprString(selector) + ", whose calls the census cannot follow to the function values they hand it: call the runner where it is named"})
	}
	return faults
}

func (w *sharedWork) own(target ast.Expr) bool {
	info := w.pass.TypesInfo
	switch x := ast.Unparen(target).(type) {
	case *ast.Ident:
		if x.Name == "_" {
			return true
		}
		variable, ok := info.ObjectOf(x).(*types.Var)
		if !ok || packageLevel(variable) || variable.IsField() {
			return false
		}
		_, pointer := variable.Type().Underlying().(*types.Pointer)
		return !pointer
	case *ast.SelectorExpr:
		selection, ok := info.Selections[x]
		if !ok || selection.Kind() != types.FieldVal {
			return false
		}
		if named := namedOf(info.TypeOf(x.X)); named != nil && named.Obj().Pkg() != nil {
			if _, scoped := w.table.RequestScoped[named.Obj().Pkg().Name()+"."+named.Obj().Name()]; scoped {
				return true
			}
		}
		return !selection.Indirect() && w.own(x.X)
	case *ast.IndexExpr:
		if t := info.TypeOf(x.X); t != nil {
			if _, array := t.Underlying().(*types.Array); array {
				return w.own(x.X)
			}
		}
	}
	return false
}

func (w *sharedWork) hand(decl *ast.FuncDecl, value ast.Expr, how string) []sharedFault {
	return w.check(decl, value, nil, value.Pos(), how, false)
}

func (w *sharedWork) check(decl *ast.FuncDecl, value ast.Expr, arguments []ast.Expr, at token.Pos, how string, started bool) []sharedFault {
	entry := ""
	if started {
		entry = ", or name " + w.pass.Pkg.Name() + "." + astread.FuncName(decl) + " in Census.UnsharedWork with why that work reaches no other " +
			"request, pinning its code"
	}
	var faults []sharedFault
	for _, key := range slices.Sorted(maps.Keys(w.strips)) {
		advice := "take them off with " + strings.Join(w.strips[key], " or ") + " before any transaction it opens, or hand it no context" + entry
		fault := func(message string) {
			faults = append(faults, sharedFault{at: at, subject: key, message: "a function value " + how + ", " + message})
		}
		for _, each := range w.resolve(decl, value, map[*types.Var]bool{}) {
			if each.unresolved != nil {
				fault("is " + types.ExprString(each.unresolved) + ", which the census cannot follow to the function literals it holds or to a function " +
					"whose code it reads: hand it a function literal, a local that holds only function literals, or a function or method" + entry)
				continue
			}
			var inputs []input
			unread := ""
			bind := func(argument ast.Expr, param func() *bound, how string) {
				if t := w.pass.TypesInfo.TypeOf(argument); t == nil || !contextual(t) || w.stripped(argument, key) {
					return
				}
				if held := param(); held != nil {
					inputs = append(inputs, input{bound: *held, how: how + " " + types.ExprString(argument)})
				} else if unread == "" {
					unread = types.ExprString(argument)
				}
			}
			switch {
			case each.literal != nil:
				inputs = w.captured(each.literal)
				for index, argument := range arguments {
					bind(argument, func() *bound { return w.literalParam(each.literal, index) }, "receives")
				}
			case each.fn != nil:
				if each.receiver != nil {
					bind(each.receiver, func() *bound { return w.receiverOf(each.fn) }, "receives its receiver")
				}
				for index, argument := range arguments {
					bind(argument, func() *bound { return w.paramOf(each.fn, index) }, "receives")
				}
			}
			if unread != "" {
				name := types.ExprString(value)
				if each.fn != nil {
					name = funcName(each.fn)
				}
				fault("hands " + unread + " to " + name + ", whose code the census does not read in this package: " + advice)
				continue
			}
			for _, held := range inputs {
				if use := w.leak(held.bound, key); use != nil {
					site, _ := report.SiteOf(w.pass, use.Pos())
					fault(held.how + " and hands it on with the steps a context holds under that key, at " + site.Path + ":" + strconv.Itoa(site.Line) +
						": " + advice)
					break
				}
			}
		}
	}
	return faults
}

func (w *sharedWork) captured(literal *ast.FuncLit) []input {
	info := w.pass.TypesInfo
	seen := map[*types.Var]bool{}
	var found []input
	ast.Inspect(literal.Body, func(visited ast.Node) bool {
		ident, ok := visited.(*ast.Ident)
		if !ok {
			return true
		}
		variable, ok := info.Uses[ident].(*types.Var)
		if !ok || seen[variable] || packageLevel(variable) || variable.IsField() || variable.Pos() >= literal.Pos() && variable.Pos() < literal.End() ||
			!contextual(variable.Type()) {
			return true
		}
		seen[variable] = true
		found = append(found, input{bound: bound{scope: literal.Body, variable: variable}, how: "captures " + variable.Name()})
		return true
	})
	return found
}

func (w *sharedWork) literalParam(literal *ast.FuncLit, index int) *bound {
	signature, ok := w.pass.TypesInfo.TypeOf(literal).(*types.Signature)
	if !ok || signature.Variadic() && index >= signature.Params().Len()-1 || index >= signature.Params().Len() {
		return nil
	}
	return &bound{scope: literal.Body, variable: signature.Params().At(index)}
}

func (w *sharedWork) paramOf(fn *types.Func, index int) *bound {
	fn = fn.Origin()
	decl := w.decls[fn]
	signature := fn.Signature()
	if decl == nil || decl.Body == nil || signature.Variadic() && index >= signature.Params().Len()-1 || index >= signature.Params().Len() {
		return nil
	}
	return &bound{scope: decl.Body, variable: signature.Params().At(index)}
}

func (w *sharedWork) receiverOf(fn *types.Func) *bound {
	fn = fn.Origin()
	decl := w.decls[fn]
	if decl == nil || decl.Body == nil || fn.Signature().Recv() == nil {
		return nil
	}
	return &bound{scope: decl.Body, variable: fn.Signature().Recv()}
}

func (w *sharedWork) stripped(value ast.Expr, key string) bool {
	c, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := calledIn(w.pass.TypesInfo, c)
	switch {
	case fn == nil || len(c.Args) == 0:
		return false
	case w.table.RequestStrips[funcName(fn)] == key:
		return true
	case fn.Pkg().Path() == "context" && carriesContext(w.pass.TypesInfo.TypeOf(c)):
		return w.stripped(c.Args[0], key)
	}
	return false
}

func (w *sharedWork) resolve(decl *ast.FuncDecl, value ast.Expr, seen map[*types.Var]bool) []target {
	info := w.pass.TypesInfo
	value = ast.Unparen(value)
	if info.Types[value].IsNil() {
		return nil
	}
	unresolved := func() []target {
		if funcTyped(info.TypeOf(value)) {
			return []target{{unresolved: value}}
		}
		return nil
	}
	switch x := value.(type) {
	case *ast.FuncLit:
		return []target{{literal: x}}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return w.resolve(decl, x.X, seen)
		}
	case *ast.CompositeLit:
		var found []target
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			found = append(found, w.resolve(decl, element, seen)...)
		}
		return found
	case *ast.CallExpr:
		var handed []ast.Expr
		fn := calledIn(info, x)
		switch {
		case info.Types[x.Fun].IsType(), fn != nil && fn.Pkg().Path() == "sync" && slices.Contains(onceWrappers, fn.Name()):
			handed = x.Args
		case appendCall(info, x):
			handed = x.Args[1:]
		default:
			return unresolved()
		}
		var found []target
		for _, argument := range handed {
			found = append(found, w.resolve(decl, argument, seen)...)
		}
		return found
	case *ast.Ident:
		switch object := info.Uses[x].(type) {
		case *types.Func:
			return []target{{fn: object}}
		case *types.Var:
			return w.resolveVar(decl, x, object, seen)
		}
		return nil
	case *ast.SelectorExpr:
		selection, ok := info.Selections[x]
		if !ok {
			if fn, ok := info.Uses[x.Sel].(*types.Func); ok {
				return []target{{fn: fn}}
			}
			return nil
		}
		switch selection.Kind() {
		case types.MethodVal:
			return []target{{fn: selection.Obj().(*types.Func), receiver: x.X}}
		case types.MethodExpr:
			return []target{{fn: selection.Obj().(*types.Func)}}
		}
	case *ast.IndexExpr, *ast.IndexListExpr:
		if fn := calledIn(info, &ast.CallExpr{Fun: x}); fn != nil {
			return []target{{fn: fn}}
		}
	}
	return unresolved()
}

func (w *sharedWork) resolveVar(decl *ast.FuncDecl, use *ast.Ident, variable *types.Var, seen map[*types.Var]bool) []target {
	info := w.pass.TypesInfo
	if packageLevel(variable) || seen[variable] || !holdsFunc(variable.Type(), map[types.Type]bool{}) {
		return nil
	}
	seen[variable] = true
	var unresolved []target
	if funcTyped(variable.Type()) {
		unresolved = []target{{unresolved: use}}
	}
	if w.paramsOf(decl)[variable] {
		return unresolved
	}
	defined := false
	var found []target
	ast.Inspect(decl.Body, func(visited ast.Node) bool {
		switch y := visited.(type) {
		case *ast.AssignStmt:
			for index, target := range y.Lhs {
				if ident, ok := ast.Unparen(target).(*ast.Ident); ok && info.ObjectOf(ident) == variable {
					defined = true
					if len(y.Lhs) == len(y.Rhs) {
						found = append(found, w.resolve(decl, y.Rhs[index], seen)...)
					} else {
						found = append(found, unresolved...)
					}
				}
			}
		case *ast.ValueSpec:
			for index, name := range y.Names {
				if info.Defs[name] != variable {
					continue
				}
				defined = true
				switch {
				case len(y.Values) == len(y.Names):
					found = append(found, w.resolve(decl, y.Values[index], seen)...)
				case len(y.Values) > 0:
					found = append(found, unresolved...)
				}
			}
		case *ast.RangeStmt:
			for _, each := range []ast.Expr{y.Key, y.Value} {
				if ident, ok := each.(*ast.Ident); ok && info.ObjectOf(ident) == variable {
					defined = true
					found = append(found, unresolved...)
				}
			}
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(y.X).(*ast.Ident); ok && y.Op == token.AND && info.Uses[ident] == variable {
				found = append(found, unresolved...)
			}
		}
		return true
	})
	if !defined {
		return unresolved
	}
	return found
}

func funcTyped(t types.Type) bool {
	if t == nil {
		return false
	}
	_, signature := t.Underlying().(*types.Signature)
	return signature
}

func (w *sharedWork) paramsOf(decl *ast.FuncDecl) map[*types.Var]bool {
	if held, ok := w.params[decl]; ok {
		return held
	}
	held := map[*types.Var]bool{}
	add := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			for _, name := range field.Names {
				if variable, ok := w.pass.TypesInfo.Defs[name].(*types.Var); ok {
					held[variable] = true
				}
			}
		}
	}
	add(decl.Recv)
	ast.Inspect(decl, func(visited ast.Node) bool {
		if signature, ok := visited.(*ast.FuncType); ok {
			add(signature.Params)
			add(signature.Results)
		}
		return true
	})
	w.params[decl] = held
	return held
}

func holdsFunc(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch x := t.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Pointer:
		return holdsFunc(x.Elem(), seen)
	case *types.Slice:
		return holdsFunc(x.Elem(), seen)
	case *types.Array:
		return holdsFunc(x.Elem(), seen)
	case *types.Chan:
		return holdsFunc(x.Elem(), seen)
	case *types.Map:
		return holdsFunc(x.Key(), seen) || holdsFunc(x.Elem(), seen)
	case *types.Struct:
		for index := range x.NumFields() {
			if holdsFunc(x.Field(index).Type(), seen) {
				return true
			}
		}
	}
	return false
}

func appendCall(info *types.Info, c *ast.CallExpr) bool {
	ident, ok := ast.Unparen(c.Fun).(*ast.Ident)
	if !ok || ident.Name != "append" {
		return false
	}
	_, builtin := info.Uses[ident].(*types.Builtin)
	return builtin
}

func (w *sharedWork) leak(root bound, key string) *ast.Ident {
	if w.clean[key][root] {
		return nil
	}
	seen := map[bound]bool{root: true}
	for _, use := range w.uses(root) {
		bad, next := w.walk(root.scope, use, key)
		if bad || w.reaches(next, key, seen) {
			return use
		}
	}
	for each := range seen {
		w.clean[key][each] = true
	}
	return nil
}

func (w *sharedWork) reaches(next []bound, key string, seen map[bound]bool) bool {
	for _, each := range next {
		if seen[each] || w.clean[key][each] {
			continue
		}
		seen[each] = true
		for _, use := range w.uses(each) {
			bad, further := w.walk(each.scope, use, key)
			if bad || w.reaches(further, key, seen) {
				return true
			}
		}
	}
	return false
}

func (w *sharedWork) uses(of bound) []*ast.Ident {
	var found []*ast.Ident
	ast.Inspect(of.scope, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && w.pass.TypesInfo.Uses[ident] == of.variable {
			found = append(found, ident)
		}
		return true
	})
	return found
}

func (w *sharedWork) parentsOf(scope *ast.BlockStmt) map[ast.Node]ast.Node {
	parents, ok := w.parents[scope]
	if !ok {
		parents = program.ParentsIn(scope)
		w.parents[scope] = parents
	}
	return parents
}

func (w *sharedWork) walk(scope *ast.BlockStmt, use *ast.Ident, key string) (bool, []bound) {
	info := w.pass.TypesInfo
	parents := w.parentsOf(scope)
	var at ast.Expr = use
	for {
		parent := parents[at]
		for {
			paren, ok := parent.(*ast.ParenExpr)
			if !ok {
				break
			}
			at, parent = paren, parents[paren]
		}
		switch x := parent.(type) {
		case *ast.CallExpr:
			index := slices.Index(x.Args, at)
			fn := calledIn(info, x)
			switch {
			case index < 0 || fn == nil:
				return true, nil
			case index == 0 && w.table.RequestStrips[funcName(fn)] == key:
				return false, nil
			case index == 0 && fn.Pkg().Path() == "context" && carriesContext(info.TypeOf(x)):
				at = x
				continue
			}
			param := w.paramOf(fn, index)
			if param == nil {
				return true, nil
			}
			return false, []bound{*param}
		case *ast.SelectorExpr:
			selection, ok := info.Selections[x]
			if !ok {
				return true, nil
			}
			switch selection.Kind() {
			case types.FieldVal:
				if !contextual(selection.Type()) {
					return false, nil
				}
				at = x
				continue
			case types.MethodVal:
				call, ok := parents[x].(*ast.CallExpr)
				if !ok || call.Fun != x {
					return true, nil
				}
				if carriesContext(info.TypeOf(at)) {
					if !carriesContext(info.TypeOf(call)) {
						return false, nil
					}
					at = call
					continue
				}
				method := selection.Obj().(*types.Func)
				if receiver := w.receiverOf(method); receiver != nil {
					return false, []bound{*receiver}
				}
				return holdsContext(method.Signature().Recv().Type()), nil
			}
			return true, nil
		case *ast.StarExpr:
			at = x
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return true, nil
			}
			at = x
		case *ast.BinaryExpr:
			return x.Op != token.EQL && x.Op != token.NEQ, nil
		case *ast.AssignStmt:
			return !slices.Contains(x.Lhs, at), nil
		default:
			return true, nil
		}
	}
}

func contextual(t types.Type) bool {
	return carriesContext(t) || holdsContext(t)
}

func carriesContext(t types.Type) bool {
	if t == nil {
		return false
	}
	if named := namedOf(t); named != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Request" {
		return true
	}
	if _, tuple := t.(*types.Tuple); tuple {
		return false
	}
	methods := types.NewMethodSet(t)
	for _, name := range []string{"Deadline", "Done", "Err", "Value"} {
		if methods.Lookup(nil, name) == nil {
			return false
		}
	}
	return true
}

func holdsContext(t types.Type) bool {
	if t == nil {
		return false
	}
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	structure, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range structure.NumFields() {
		field := structure.Field(index).Type()
		if _, value := field.Underlying().(*types.Struct); carriesContext(field) || value && holdsContext(field) {
			return true
		}
	}
	return false
}

func (w *sharedWork) stripFaults() {
	pass := w.pass
	name := pass.Pkg.Name()
	for _, strip := range slices.Sorted(maps.Keys(w.table.RequestStrips)) {
		key := w.table.RequestStrips[strip]
		stripPackage, stripFunc, _ := strings.Cut(strip, ".")
		keyPackage, keyType, _ := strings.Cut(key, ".")
		var fn *types.Func
		if stripPackage == name {
			fn, _ = pass.Pkg.Scope().Lookup(stripFunc).(*types.Func)
		}
		var declared *types.TypeName
		if keyPackage == name {
			declared, _ = pass.Pkg.Scope().Lookup(keyType).(*types.TypeName)
		}
		_, scoped := w.table.RequestScoped[key]
		switch {
		case fn == nil && declared == nil:
		case stripPackage != keyPackage:
			var named types.Object = declared
			if fn != nil {
				named = fn
			}
			report.Reportf(pass, named.Pos(), "%s: %s: Census.RequestStrips names it for %s, a key of another package, which only its own package stores under: "+
				"name a function of that package", checkStop, strip, key)
		case fn == nil:
			report.Reportf(pass, declared.Pos(), "%s: %s: Census.RequestStrips names it for this key, and package %s declares no function of that name: "+
				"take the entry off, or point it at the function", checkStop, strip, name)
		case declared == nil:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and package %s declares no type of that name: point the entry at "+
				"the key its function clears", checkStop, strip, key, name)
		case !scoped:
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, which Census.RequestScoped does not name: name the key there, "+
				"or take the entry off", checkStop, strip, key)
		case !w.clears(fn, key):
			report.Reportf(pass, fn.Pos(), "%s: %s: Census.RequestStrips names it for %s, and a return of it answers no context that holds nil under "+
				"that key, or it hands the context it is handed to more than that return: return context.WithValue of its parameter, the key and nil, "+
				"wrapped only in context.WithValue of keys proven other or in another entry's call, hand its parameter nowhere else, or take the entry off",
				checkStop, strip, key)
		}
	}
}

func (w *sharedWork) clears(fn *types.Func, key string) bool {
	name := funcName(fn) + " " + key
	if done, ok := w.cleared[name]; ok {
		return done
	}
	w.cleared[name] = false
	decl := w.decls[fn]
	if decl == nil || decl.Body == nil {
		return false
	}
	params := map[*types.Var]bool{}
	for param := range fn.Signature().Params().Variables() {
		params[param] = true
	}
	bases := map[*ast.Ident]bool{}
	returns := 0
	clears := true
	ast.Inspect(decl.Body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if len(x.Results) != 1 {
				clears = false
				break
			}
			base := w.clearedFrom(x.Results[0], key)
			if base == nil || !params[w.pass.TypesInfo.Uses[base].(*types.Var)] {
				clears = false
				break
			}
			bases[base] = true
		}
		return true
	})
	ast.Inspect(decl.Body, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok {
			if variable, ok := w.pass.TypesInfo.Uses[ident].(*types.Var); ok && params[variable] && !bases[ident] {
				clears = false
			}
		}
		return true
	})
	w.cleared[name] = returns > 0 && clears
	return w.cleared[name]
}

func (w *sharedWork) clearedFrom(value ast.Expr, key string) *ast.Ident {
	info := w.pass.TypesInfo
	cleared := false
	for {
		value = ast.Unparen(value)
		if ident, ok := value.(*ast.Ident); ok {
			if _, variable := info.Uses[ident].(*types.Var); !cleared || !variable {
				return nil
			}
			return ident
		}
		c, ok := value.(*ast.CallExpr)
		if !ok {
			return nil
		}
		fn := calledIn(info, c)
		switch {
		case fn == nil:
			return nil
		case fn.Pkg().Path() == "context" && fn.Name() == "WithValue" && len(c.Args) == 3:
			switch name := keyName(info, c.Args[1]); {
			case name == key:
				if !cleared && !nilValue(info, c.Args[2]) {
					return nil
				}
				cleared = true
			case name == "" && !cleared:
				return nil
			}
		case w.table.RequestStrips[funcName(fn)] == key && fn.Pkg() == w.pass.Pkg && len(c.Args) == 1:
			if !w.clears(fn, key) {
				return nil
			}
			cleared = true
		default:
			return nil
		}
		value = c.Args[0]
	}
}

func keyName(info *types.Info, key ast.Expr) string {
	literal, ok := ast.Unparen(key).(*ast.CompositeLit)
	if !ok || len(literal.Elts) > 0 {
		return ""
	}
	named := namedOf(info.TypeOf(literal))
	if named == nil || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Name() + "." + named.Obj().Name()
}

func nilValue(info *types.Info, value ast.Expr) bool {
	value = ast.Unparen(value)
	if info.Types[value].IsNil() {
		return true
	}
	c, ok := value.(*ast.CallExpr)
	return ok && len(c.Args) == 1 && info.Types[c.Fun].IsType() && nilValue(info, c.Args[0])
}
