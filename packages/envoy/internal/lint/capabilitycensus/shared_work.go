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
)

const singleflightPath = "golang.org/x/sync/singleflight"

type sharedWork struct {
	pass     *analysis.Pass
	table    Census
	strips   map[string][]string
	decls    map[*types.Func]*ast.FuncDecl
	params   map[*ast.FuncDecl]map[*types.Var]bool
	parents  map[*ast.BlockStmt]map[ast.Node]ast.Node
	clean    map[string]map[bound]bool
	cleared  map[string]bool
	runners  map[*types.Func]runnerKind
	wrappers map[*types.Func]bool
}

type runnerKind uint8

const (
	groupRunner runnerKind = iota + 1
	onceRunner
)

type bound struct {
	scope    *ast.BlockStmt
	variable *types.Var
}

type input struct {
	bound
	how string
}

type operand struct {
	expr   ast.Expr
	result int
	t      types.Type
}

func (o operand) String() string {
	if o.result < 0 {
		return types.ExprString(o.expr)
	}
	return "result " + strconv.Itoa(o.result+1) + " of " + types.ExprString(o.expr)
}

type target struct {
	literal    *ast.FuncLit
	fn         *types.Func
	receiver   *operand
	expression bool
	unresolved string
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
	Path, Name                       string
	Site, Declared                   report.Site
}

func (*sharedWorkFact) AFact() {}

func (f *sharedWorkFact) String() string { return strconv.Itoa(len(f.Faults)) + " shared work faults" }

func sharedWorkFaults(pass *analysis.Pass, table Census) []sharedFact {
	path := pass.Pkg.Path()
	if len(table.RequestStrips) == 0 || !report.InModule(path) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return nil
	}
	w := &sharedWork{pass: pass, table: table, strips: map[string][]string{}, decls: map[*types.Func]*ast.FuncDecl{},
		params: map[*ast.FuncDecl]map[*types.Var]bool{}, parents: map[*ast.BlockStmt]map[ast.Node]ast.Node{}, clean: map[string]map[bound]bool{},
		cleared: map[string]bool{}, runners: map[*types.Func]runnerKind{}, wrappers: map[*types.Func]bool{}}
	w.readRunners()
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
					faults = append(faults, w.check(decl, w.operandOf(x.Call.Fun), w.operands(x.Call.Args), x.Pos(), "started by a go statement", true)...)
				case *ast.SendStmt:
					faults = append(faults, w.hand(decl, w.operandOf(x.Value), "sent on "+types.ExprString(x.Chan))...)
				case *ast.AssignStmt:
					if x.Tok != token.ASSIGN {
						break
					}
					values := w.operands(x.Rhs)
					for index, target := range x.Lhs {
						if index < len(values) && !w.own(target) {
							faults = append(faults, w.hand(decl, values[index], "stored in "+types.ExprString(target))...)
						}
					}
				}
				return true
			})
			if len(faults) == 0 {
				continue
			}
			name := astread.FuncName(decl)
			code := declarationHash(pass.Fset, &ast.FuncDecl{Recv: decl.Recv, Name: decl.Name, Type: decl.Type, Body: decl.Body})
			declaredAt, _ := report.SiteOf(pass, decl.Pos())
			for _, fault := range faults {
				site, _ := report.SiteOf(pass, fault.at)
				found = append(found, sharedFact{Function: pass.Pkg.Name() + "." + name, Subject: fault.subject, Message: fault.message, Code: code,
					Path: path, Name: name, Site: site, Declared: declaredAt})
			}
		}
	}
	if len(found) > 0 && path != apiPath {
		pass.ExportPackageFact(&sharedWorkFact{Faults: found})
	}
	return found
}

func (w *sharedWork) readRunners() {
	method := func(path, typeName, name string, kind runnerKind) {
		pkg := importedPackage(w.pass.Pkg, path)
		if pkg == nil {
			return
		}
		declared, ok := pkg.Scope().Lookup(typeName).(*types.TypeName)
		if !ok {
			return
		}
		if fn, ok := lookedUpMethod(declared, name); ok {
			w.runners[fn] = kind
		}
	}
	method(singleflightPath, "Group", "Do", groupRunner)
	method(singleflightPath, "Group", "DoChan", groupRunner)
	method("sync", "Once", "Do", onceRunner)
	if sync := importedPackage(w.pass.Pkg, "sync"); sync != nil {
		for _, name := range []string{"OnceFunc", "OnceValue", "OnceValues"} {
			if fn, ok := sync.Scope().Lookup(name).(*types.Func); ok {
				w.wrappers[fn] = true
			}
		}
	}
}

func lookedUpMethod(declared *types.TypeName, name string) (*types.Func, bool) {
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(declared.Type()), false, declared.Pkg(), name)
	fn, ok := object.(*types.Func)
	return fn, ok
}

func importedPackage(from *types.Package, path string) *types.Package {
	seen := map[*types.Package]bool{}
	queue := []*types.Package{from}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		if pkg.Path() == path {
			return pkg
		}
		queue = append(queue, pkg.Imports()...)
	}
	return nil
}

func (w *sharedWork) runnerOf(fn *types.Func) runnerKind {
	if fn == nil {
		return 0
	}
	return w.runners[fn.Origin()]
}

func (w *sharedWork) call(decl *ast.FuncDecl, c *ast.CallExpr) []sharedFault {
	fn := calledIn(w.pass.TypesInfo, c)
	kind := w.runnerOf(fn)
	if kind == 0 {
		return nil
	}
	receiver, operands := w.callOperands(c)
	how := "handed to " + funcName(fn) + ", which runs it once for every caller that joins its key"
	if kind == onceRunner {
		if receiver == nil || receiver.result < 0 && w.own(receiver.expr) {
			return nil
		}
		how = "handed to " + funcName(fn) + " on " + receiver.String() + ", which is not the function's own"
	}
	var faults []sharedFault
	params := fn.Signature().Params()
	for index := range min(params.Len(), len(operands)) {
		if funcTyped(params.At(index).Type()) {
			faults = append(faults, w.hand(decl, operands[index], how)...)
		}
	}
	return faults
}

func (w *sharedWork) operandOf(value ast.Expr) operand {
	return operand{expr: value, result: -1, t: w.pass.TypesInfo.TypeOf(value)}
}

func (w *sharedWork) operands(values []ast.Expr) []operand {
	if len(values) == 1 {
		if tuple, ok := w.pass.TypesInfo.TypeOf(values[0]).(*types.Tuple); ok {
			results := make([]operand, tuple.Len())
			for index := range tuple.Len() {
				results[index] = operand{expr: values[0], result: index, t: tuple.At(index).Type()}
			}
			return results
		}
	}
	held := make([]operand, len(values))
	for index, value := range values {
		held[index] = w.operandOf(value)
	}
	return held
}

func (w *sharedWork) callOperands(c *ast.CallExpr) (*operand, []operand) {
	operands := w.operands(c.Args)
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, operands
	}
	selection, ok := w.pass.TypesInfo.Selections[selector]
	switch {
	case !ok:
	case selection.Kind() == types.MethodVal:
		receiver := w.operandOf(selector.X)
		return &receiver, operands
	case selection.Kind() == types.MethodExpr && len(operands) > 0:
		return &operands[0], operands[1:]
	}
	return nil, operands
}

func (w *sharedWork) runnerValue(selector *ast.SelectorExpr) []sharedFault {
	selection, ok := w.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() == types.FieldVal {
		return nil
	}
	fn := selection.Obj().(*types.Func)
	kind := w.runnerOf(fn)
	if kind == 0 || kind == onceRunner && selection.Kind() == types.MethodVal && w.own(selector.X) {
		return nil
	}
	var faults []sharedFault
	for _, key := range slices.Sorted(maps.Keys(w.strips)) {
		faults = append(faults, sharedFault{at: selector.Pos(), subject: key, message: "it takes " + funcName(fn) + " as a value, " +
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
	case *ast.UnaryExpr:
		return x.Op == token.AND && w.own(x.X)
	case *ast.SelectorExpr:
		selection, ok := info.Selections[x]
		if !ok || selection.Kind() != types.FieldVal {
			return false
		}
		if named := namedOf(info.TypeOf(x.X)); named != nil && named.Obj().Pkg() != nil {
			if _, scoped := w.table.scopedType(named.Obj()); scoped {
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

func (w *sharedWork) hand(decl *ast.FuncDecl, value operand, how string) []sharedFault {
	return w.check(decl, value, nil, value.expr.Pos(), how, false)
}

func (w *sharedWork) check(decl *ast.FuncDecl, value operand, operands []operand, at token.Pos, how string, started bool) []sharedFault {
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
		for _, each := range w.resolveOperand(decl, value) {
			if each.unresolved != "" {
				fault("is " + each.unresolved + ", which the census cannot follow to the function literals it holds or to a function " +
					"whose code it reads: hand it a function literal, a local that holds only function literals, or a function or method" + entry)
				continue
			}
			var inputs []input
			unread := ""
			bind := func(handed operand, param func() *bound, how string) {
				if handed.t == nil || !contextual(handed.t) || w.stripped(handed, key) {
					return
				}
				if held := param(); held != nil {
					inputs = append(inputs, input{bound: *held, how: how + " " + handed.String()})
				} else if unread == "" {
					unread = handed.String()
				}
			}
			arguments := operands
			switch {
			case each.literal != nil:
				inputs = w.captured(each.literal)
				for index, argument := range arguments {
					bind(argument, func() *bound { return w.literalParam(each.literal, index) }, "receives")
				}
			case each.fn != nil:
				receiver := each.receiver
				if each.expression && len(arguments) > 0 {
					receiver, arguments = &arguments[0], arguments[1:]
				}
				if receiver != nil {
					bind(*receiver, func() *bound { return w.receiverOf(each.fn) }, "receives its receiver")
				}
				for index, argument := range arguments {
					bind(argument, func() *bound { return w.paramOf(each.fn, index) }, "receives")
				}
			}
			if unread != "" {
				name := value.String()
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

func (w *sharedWork) stripped(value operand, key string) bool {
	c, ok := ast.Unparen(value.expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := calledIn(w.pass.TypesInfo, c)
	if fn == nil || len(c.Args) == 0 {
		return false
	}
	results := fn.Signature().Results()
	switch at := max(value.result, 0); {
	case w.table.strip(fn) == key:
		return true
	case fn.Pkg().Path() == "context" && at < results.Len() && carriesContext(results.At(at).Type()):
		return w.stripped(w.operandOf(c.Args[0]), key)
	}
	return false
}

func (w *sharedWork) resolveOperand(decl *ast.FuncDecl, value operand) []target {
	if value.result < 0 {
		return w.resolve(decl, value.expr, map[*types.Var]bool{})
	}
	if funcTyped(value.t) && !contextCode(w.pass.TypesInfo, value.expr, value.t) {
		return []target{{unresolved: value.String()}}
	}
	return nil
}

func (w *sharedWork) resolve(decl *ast.FuncDecl, value ast.Expr, seen map[*types.Var]bool) []target {
	info := w.pass.TypesInfo
	value = ast.Unparen(value)
	if info.Types[value].IsNil() || contextCode(info, value, info.TypeOf(value)) {
		return nil
	}
	unresolved := func() []target {
		if funcTyped(info.TypeOf(value)) {
			return []target{{unresolved: types.ExprString(value)}}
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
		case info.Types[x.Fun].IsType(), fn != nil && w.wrappers[fn.Origin()]:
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
		switch {
		case selection.Kind() == types.FieldVal:
		case types.IsInterface(selection.Recv()):
			return unresolved()
		case selection.Kind() == types.MethodVal:
			receiver := w.operandOf(x.X)
			return []target{{fn: selection.Obj().(*types.Func), receiver: &receiver}}
		case selection.Kind() == types.MethodExpr:
			return []target{{fn: selection.Obj().(*types.Func), expression: true}}
		}
	case *ast.IndexExpr, *ast.IndexListExpr:
		if fn := calledIn(info, &ast.CallExpr{Fun: x}); fn != nil {
			return []target{{fn: fn}}
		}
	}
	return unresolved()
}

func contextCode(info *types.Info, value ast.Expr, t types.Type) bool {
	if program.ContextFunc(t) {
		return true
	}
	c, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok || !funcTyped(t) {
		return false
	}
	fn := calledIn(info, c)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "context"
}

func (w *sharedWork) resolveVar(decl *ast.FuncDecl, use *ast.Ident, variable *types.Var, seen map[*types.Var]bool) []target {
	info := w.pass.TypesInfo
	if packageLevel(variable) || seen[variable] || !holdsFunc(variable.Type(), map[types.Type]bool{}) {
		return nil
	}
	seen[variable] = true
	var unresolved []target
	if funcTyped(variable.Type()) {
		unresolved = []target{{unresolved: use.Name}}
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
			case index == 0 && w.table.strip(fn) == key:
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
				method := selection.Obj().(*types.Func)
				if contextMethod(method) {
					if !handsContext(info.TypeOf(call)) {
						return false, nil
					}
					at = call
					continue
				}
				if receiver := w.receiverOf(method); receiver != nil {
					return false, []bound{*receiver}
				}
				return contextual(method.Signature().Recv().Type()), nil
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

func (census Census) strip(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	name := funcName(fn)
	if !census.means(name, fn.Pkg().Path()) {
		return ""
	}
	return census.RequestStrips[name]
}

func (census Census) scopedType(object types.Object) (string, bool) {
	if object == nil || object.Pkg() == nil {
		return "", false
	}
	name := object.Pkg().Name() + "." + object.Name()
	_, scoped := census.RequestScoped[name]
	return name, scoped && census.means(name, object.Pkg().Path())
}

func contextMethod(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "context":
		return true
	case "net/http":
		return namedKey(fn.Signature().Recv().Type()) == "net/http.Request"
	}
	return false
}

func handsContext(t types.Type) bool {
	if tuple, ok := t.(*types.Tuple); ok {
		for each := range tuple.Variables() {
			if contextual(each.Type()) {
				return true
			}
		}
		return false
	}
	return contextual(t)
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
