package eventtypes

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

type valueKind uint8

const (
	plainValue valueKind = iota
	elementValue
	unfollowedValue
)

type located struct {
	expr ast.Expr
	kind valueKind
}

type paramPlace struct {
	fn       *types.Func
	index    int
	variadic bool
}

type placedCall struct {
	call   *ast.CallExpr
	callee *types.Func
	shift  int
}

type root struct {
	value located
	into  token.Pos
}

type traced struct {
	texts  map[string][]token.Pos
	faults []placed
}

type placed struct {
	at   token.Pos
	what string
}

func (t *traced) add(text string, at token.Pos) {
	if t.texts == nil {
		t.texts = map[string][]token.Pos{}
	}
	t.texts[text] = append(t.texts[text], at)
}

func (t *traced) fault(at token.Pos, what string) {
	t.faults = append(t.faults, placed{at: at, what: what})
}

type tracer struct {
	pass *analysis.Pass
	info *types.Info

	writes         map[*types.Var][]located
	params         map[*types.Var]paramPlace
	declared       map[*types.Func]bool
	calls          map[*types.Func][]placedCall
	interfaceCalls map[string][]placedCall
	results        map[*types.Func][]located
	asValues       map[*types.Func]bool
	opaque         map[*types.Var]string
	following      map[types.Object]bool

	roots      []root
	into       token.Pos
	joining    int
	found      []Write
	faults     []Fault
	sinkParams map[*types.Func]map[int]token.Pos
	sinkVars   map[*types.Var]token.Pos
	unstored   map[*types.Var]token.Pos
	stores     []string
}

func newTracer(pass *analysis.Pass, files []*ast.File) *tracer {
	tr := &tracer{
		pass:           pass,
		info:           pass.TypesInfo,
		writes:         map[*types.Var][]located{},
		params:         map[*types.Var]paramPlace{},
		declared:       map[*types.Func]bool{},
		calls:          map[*types.Func][]placedCall{},
		interfaceCalls: map[string][]placedCall{},
		results:        map[*types.Func][]located{},
		asValues:       map[*types.Func]bool{},
		opaque:         map[*types.Var]string{},
		following:      map[types.Object]bool{},
		sinkParams:     map[*types.Func]map[int]token.Pos{},
		sinkVars:       map[*types.Var]token.Pos{},
		unstored:       map[*types.Var]token.Pos{},
	}
	for _, file := range files {
		tr.declare(file)
	}
	for _, file := range files {
		tr.index(file)
	}
	tr.collectRoots()
	return tr
}

func (tr *tracer) declare(file *ast.File) {
	for _, declaration := range file.Decls {
		decl, ok := declaration.(*ast.FuncDecl)
		if !ok || decl.Body == nil {
			continue
		}
		fn, ok := tr.info.Defs[decl.Name].(*types.Func)
		if !ok {
			continue
		}
		tr.declared[fn] = true
		if receiver := fn.Signature().Recv(); receiver != nil {
			tr.opaque[receiver] = "a receiver, whose value the rule does not follow"
		}
		signature := fn.Signature()
		params := signature.Params()
		for index := range params.Len() {
			tr.params[params.At(index)] = paramPlace{fn: fn, index: index, variadic: signature.Variadic() && index == params.Len()-1}
		}
		if signature.Results().Len() != 1 {
			continue
		}
		ast.Inspect(decl.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				if len(n.Results) == 1 {
					tr.results[fn] = append(tr.results[fn], located{expr: n.Results[0]})
				}
			}
			return true
		})
	}
}

func (tr *tracer) index(file *ast.File) {
	called := map[*ast.Ident]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			plain := len(n.Lhs) == len(n.Rhs) && (n.Tok == token.ASSIGN || n.Tok == token.DEFINE)
			for index, target := range n.Lhs {
				if plain {
					tr.store(target, located{expr: n.Rhs[index]})
				} else {
					tr.store(target, located{expr: n.Rhs[min(index, len(n.Rhs)-1)], kind: unfollowedValue})
				}
			}
		case *ast.ValueSpec:
			for index, name := range n.Names {
				switch {
				case len(n.Values) == len(n.Names):
					tr.store(name, located{expr: n.Values[index]})
				case len(n.Values) > 0:
					tr.store(name, located{expr: n.Values[0], kind: unfollowedValue})
				}
			}
		case *ast.RangeStmt:
			if n.Key != nil {
				tr.store(n.Key, located{expr: n.X, kind: unfollowedValue})
			}
			if n.Value != nil {
				tr.store(n.Value, located{expr: n.X, kind: elementValue})
			}
		case *ast.FuncLit:
			for _, field := range n.Type.Params.List {
				for _, name := range field.Names {
					if param, ok := tr.info.Defs[name].(*types.Var); ok {
						tr.opaque[param] = "a parameter of a function literal, whose calls the rule does not follow"
					}
				}
			}
		case *ast.CompositeLit:
			tr.indexLiteral(n)
		case *ast.CallExpr:
			callee, shift, name := tr.callee(n.Fun)
			if name != nil {
				called[name] = true
			}
			if callee == nil {
				break
			}
			call := placedCall{call: n, callee: callee, shift: shift}
			switch {
			case isInterfaceMethod(callee):
				tr.interfaceCalls[callee.Id()] = append(tr.interfaceCalls[callee.Id()], call)
			case callee.Pkg() == tr.pass.Pkg:
				tr.calls[callee] = append(tr.calls[callee], call)
			default:
				tr.foreignCall(call)
			}
		}
		return true
	})
	ast.Inspect(file, func(node ast.Node) bool {
		name, ok := node.(*ast.Ident)
		if !ok || called[name] {
			return true
		}
		fn, ok := tr.info.Uses[name].(*types.Func)
		if !ok {
			return true
		}
		fn = fn.Origin()
		tr.asValues[fn] = true
		var fact sinkParams
		if fn.Pkg() != tr.pass.Pkg && tr.pass.ImportObjectFact(fn, &fact) && len(fact.Params) > 0 {
			tr.faults = append(tr.faults, Fault{At: tr.site(name.Pos()), What: functionName(fn) + ", used as a value, whose calls the rule does not follow", Into: fact.Params[0].Into})
		}
		return true
	})
}

func (tr *tracer) foreignCall(call placedCall) {
	var fact sinkParams
	if !tr.pass.ImportObjectFact(call.callee, &fact) {
		return
	}
	signature := call.callee.Signature()
	for _, param := range fact.Params {
		variadic := signature.Variadic() && param.Index == signature.Params().Len()-1
		args, problem := arguments(call, param.Index, variadic)
		if problem != "" {
			tr.rootFault(call.call.Pos(), call.call.Pos(), problem)
			continue
		}
		for _, arg := range args {
			tr.roots = append(tr.roots, root{value: located{expr: arg}, into: arg.Pos()})
		}
	}
}

func arguments(call placedCall, index int, variadic bool) ([]ast.Expr, string) {
	at := index + call.shift
	args := call.call.Args
	switch {
	case variadic && call.call.Ellipsis.IsValid():
		return nil, fmt.Sprintf("a call that passes a slice to %s's variadic parameter", functionName(call.callee))
	case variadic:
		return args[min(at, len(args)):], ""
	case at < len(args):
		return args[at : at+1], ""
	default:
		return nil, fmt.Sprintf("a call that passes another call's several results to %s", functionName(call.callee))
	}
}

func (tr *tracer) store(target ast.Expr, value located) {
	var object types.Object
	switch e := ast.Unparen(target).(type) {
	case *ast.Ident:
		if object = tr.info.Defs[e]; object == nil {
			object = tr.info.Uses[e]
		}
	case *ast.IndexExpr:
		tr.store(e.X, located{expr: value.expr, kind: unfollowedValue})
		return
	case *ast.SelectorExpr:
		if selection, ok := tr.info.Selections[e]; ok {
			object = selection.Obj()
		} else {
			object = tr.info.Uses[e.Sel]
		}
	}
	if variable, ok := object.(*types.Var); ok {
		variable = variable.Origin()
		tr.writes[variable] = append(tr.writes[variable], value)
	}
}

func (tr *tracer) indexLiteral(literal *ast.CompositeLit) {
	structure := tr.literalStruct(literal)
	for index, element := range literal.Elts {
		if pair, keyed := element.(*ast.KeyValueExpr); keyed {
			key, ok := pair.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if field, ok := tr.info.Uses[key].(*types.Var); ok && field.IsField() {
				field = field.Origin()
				tr.writes[field] = append(tr.writes[field], located{expr: pair.Value})
			}
			continue
		}
		if structure != nil && index < structure.NumFields() {
			field := structure.Field(index).Origin()
			tr.writes[field] = append(tr.writes[field], located{expr: element})
		}
	}
}

func (tr *tracer) literalStruct(literal *ast.CompositeLit) *types.Struct {
	typ := tr.info.TypeOf(literal)
	if typ == nil {
		return nil
	}
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	structure, _ := typ.Underlying().(*types.Struct)
	return structure
}

func (tr *tracer) callee(fun ast.Expr) (*types.Func, int, *ast.Ident) {
	fun = ast.Unparen(fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	switch f := fun.(type) {
	case *ast.Ident:
		fn, ok := tr.info.Uses[f].(*types.Func)
		if !ok {
			return nil, 0, f
		}
		return fn.Origin(), 0, f
	case *ast.SelectorExpr:
		shift := 0
		var fn *types.Func
		if selection, ok := tr.info.Selections[f]; ok {
			fn, _ = selection.Obj().(*types.Func)
			if selection.Kind() == types.MethodExpr {
				shift = 1
			}
		} else {
			fn, _ = tr.info.Uses[f.Sel].(*types.Func)
		}
		if fn == nil {
			return nil, 0, f.Sel
		}
		return fn.Origin(), shift, f.Sel
	}
	return nil, 0, nil
}

func (tr *tracer) collectRoots() {
	for variable, stored := range tr.writes {
		if !isEventType(variable) {
			var fact sinkVar
			if variable.Pkg() == nil || variable.Pkg() == tr.pass.Pkg || !tr.pass.ImportObjectFact(variable, &fact) {
				continue
			}
			tr.stores = append(tr.stores, fact.Key)
		}
		for _, value := range stored {
			tr.roots = append(tr.roots, root{value: value, into: value.expr.Pos()})
		}
	}
	slices.SortFunc(tr.roots, func(a, b root) int { return cmp.Compare(a.into, b.into) })
}

func isEventType(variable *types.Var) bool {
	if !variable.IsField() || variable.Name() != "Type" || variable.Pkg() == nil || variable.Pkg().Path() != modelPackage {
		return false
	}
	event, ok := variable.Pkg().Scope().Lookup("Event").(*types.TypeName)
	if !ok {
		return false
	}
	structure, ok := event.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for index := range structure.NumFields() {
		if structure.Field(index) == variable {
			return true
		}
	}
	return false
}

func (tr *tracer) followRoots() {
	for _, r := range tr.roots {
		tr.into = r.into
		var found traced
		tr.follow(r.value, &found)
		into := tr.site(r.into)
		for _, fault := range found.faults {
			tr.faults = append(tr.faults, Fault{At: tr.site(fault.at), What: fault.what, Into: into})
		}
		for text, origins := range found.texts {
			if text == "" {
				continue
			}
			for _, from := range origins {
				tr.found = append(tr.found, Write{Type: text, Into: into, From: tr.site(from)})
			}
		}
	}
}

func (tr *tracer) rootFault(at, into token.Pos, what string) {
	tr.faults = append(tr.faults, Fault{At: tr.site(at), What: what, Into: tr.site(into)})
}

func (tr *tracer) site(pos token.Pos) report.Site {
	site, _ := report.SiteOf(tr.pass, pos)
	return site
}

func (tr *tracer) exportSinks() {
	for fn, params := range tr.sinkParams {
		fact := &sinkParams{}
		for _, index := range slices.Sorted(maps.Keys(params)) {
			fact.Params = append(fact.Params, SinkParam{Index: index, Into: tr.site(params[index])})
		}
		tr.pass.ExportObjectFact(fn, fact)
	}
	for variable, into := range tr.sinkVars {
		tr.pass.ExportObjectFact(variable, &sinkVar{Into: tr.site(into), Key: tr.site(variable.Pos()).String()})
	}
}

func (tr *tracer) unstoredSinks() []Unstored {
	var unstored []Unstored
	for variable, at := range tr.unstored {
		unstored = append(unstored, Unstored{Key: tr.site(variable.Pos()).String(), Fault: Fault{
			At:   tr.site(at),
			What: describe(variable) + ", which no package the Dispatch server reaches stores a value in",
			Into: tr.site(tr.sinkVars[variable]),
		}})
	}
	return unstored
}

func (tr *tracer) follow(value located, into *traced) {
	at := value.expr.Pos()
	switch value.kind {
	case unfollowedValue:
		into.fault(at, "one of several values of "+types.ExprString(value.expr)+", or a value built from the one before")
		return
	case elementValue:
		tr.followElements(value.expr, into)
		return
	}
	expr := ast.Unparen(value.expr)
	if text, ok := tr.constant(expr); ok {
		into.add(text, expr.Pos())
		return
	}
	switch e := expr.(type) {
	case *ast.Ident:
		if tr.followObject(tr.info.Uses[e], at, into) {
			return
		}
	case *ast.SelectorExpr:
		if selection, ok := tr.info.Selections[e]; ok {
			if selection.Kind() == types.FieldVal && tr.followObject(selection.Obj(), at, into) {
				return
			}
		} else if tr.followObject(tr.info.Uses[e.Sel], at, into) {
			return
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			tr.followConcatenation(e, into)
			return
		}
	case *ast.CallExpr:
		tr.followCall(e, into)
		return
	}
	into.fault(at, types.ExprString(value.expr))
}

func (tr *tracer) constant(expr ast.Expr) (string, bool) {
	value := tr.info.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

func (tr *tracer) followConcatenation(e *ast.BinaryExpr, into *traced) {
	var head, tail traced
	tr.joining++
	tr.follow(located{expr: e.X}, &head)
	tr.follow(located{expr: e.Y}, &tail)
	tr.joining--
	into.faults = append(into.faults, head.faults...)
	into.faults = append(into.faults, tail.faults...)
	for side, found := range map[ast.Expr]*traced{e.X: &head, e.Y: &tail} {
		if len(found.texts) == 0 && len(found.faults) == 0 {
			into.fault(side.Pos(), "a concatenation onto "+types.ExprString(side)+", which holds no string the rule finds (another event's type, or its own value through a cycle)")
		}
	}
	for left := range head.texts {
		for right := range tail.texts {
			into.add(left+right, e.Pos())
		}
	}
}

func (tr *tracer) followObject(object types.Object, at token.Pos, into *traced) bool {
	named, ok := object.(*types.Var)
	if !ok {
		return false
	}
	variable := named.Origin()
	if why, ok := tr.opaque[variable]; ok {
		into.fault(at, why)
		return true
	}
	if isEventType(variable) {
		return true
	}
	place, isParam := tr.params[variable]
	shared := variable.IsField() || variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
	stored := tr.writes[variable]
	switch {
	case isParam:
	case shared && variable.Pkg() != tr.pass.Pkg:
		into.fault(at, fmt.Sprintf("%s of package %s, whose stores in that package the rule cannot see", describe(variable), variable.Pkg().Path()))
		return true
	case shared:
		if variable.Exported() {
			if tr.joining == 0 {
				if _, held := tr.sinkVars[variable]; !held {
					tr.sinkVars[variable] = tr.into
				}
				if _, held := tr.unstored[variable]; !held && len(stored) == 0 {
					tr.unstored[variable] = at
				}
			} else {
				into.fault(at, describe(variable)+", which a concatenation joins into an event's type: a package that stores in it would be checked against the value unjoined")
			}
		} else if len(stored) == 0 {
			into.fault(at, describe(variable)+", which the package stores no value in")
			return true
		}
	case len(stored) == 0:
		return false
	}
	if tr.following[variable] {
		return true
	}
	tr.following[variable] = true
	defer delete(tr.following, variable)
	if isParam {
		tr.followArguments(place, at, into)
	}
	for _, value := range stored {
		tr.follow(value, into)
	}
	return true
}

func describe(variable *types.Var) string {
	if variable.IsField() {
		return "the field " + variable.Name()
	}
	return "the variable " + variable.Name()
}

func (tr *tracer) followArguments(place paramPlace, at token.Pos, into *traced) {
	fn := place.fn
	name := functionName(fn)
	method := fn.Signature().Recv() != nil
	if tr.asValues[fn] {
		into.fault(at, "a parameter of "+name+", which the package also uses as a value, whose calls the rule does not follow")
	}
	if method && fn.Exported() {
		into.fault(at, "a parameter of the exported method "+name+", which a call through an interface in another package may reach")
	}
	calls := slices.Clone(tr.calls[fn])
	if method {
		for _, call := range tr.interfaceCalls[fn.Id()] {
			if types.Identical(call.callee.Type(), fn.Type()) {
				calls = append(calls, call)
			}
		}
	}
	if !method && fn.Exported() {
		if tr.joining > 0 {
			into.fault(at, "a parameter of the exported "+name+", which a concatenation joins into an event's type: a package that calls it would be checked against the value unjoined")
		} else {
			if _, held := tr.sinkParams[fn]; !held {
				tr.sinkParams[fn] = map[int]token.Pos{}
			}
			if _, held := tr.sinkParams[fn][place.index]; !held {
				tr.sinkParams[fn][place.index] = tr.into
			}
		}
	} else if len(calls) == 0 && !tr.asValues[fn] && !fn.Exported() {
		into.fault(at, "a parameter of "+name+", which no call of the package reaches")
	}
	for _, call := range calls {
		args, problem := arguments(call, place.index, place.variadic)
		if problem != "" {
			into.fault(call.call.Pos(), problem)
			continue
		}
		for _, arg := range args {
			tr.follow(located{expr: arg}, into)
		}
	}
}

func (tr *tracer) followCall(call *ast.CallExpr, into *traced) {
	if tr.info.Types[call.Fun].IsType() && len(call.Args) == 1 {
		tr.follow(located{expr: call.Args[0]}, into)
		return
	}
	at := call.Pos()
	fn, shift, _ := tr.callee(call.Fun)
	switch {
	case fn == nil:
		into.fault(at, "a call of "+types.ExprString(call.Fun)+", a function value or a builtin, whose result the rule cannot see")
		return
	case isInterfaceMethod(fn):
		into.fault(at, "a call of the interface method "+functionName(fn)+", whose result the rule cannot see")
		return
	case fn.Pkg() != tr.pass.Pkg:
		into.fault(at, "a call of "+functionName(fn)+", a function of another package, whose result the rule cannot see")
		return
	case shift != 0 || fn.Signature().Results().Len() != 1 || !tr.declared[fn]:
		into.fault(at, "a call of "+functionName(fn)+" the rule cannot follow to the one value it returns")
		return
	}
	if tr.following[fn] {
		return
	}
	tr.following[fn] = true
	defer delete(tr.following, fn)
	for _, value := range tr.results[fn] {
		tr.follow(value, into)
	}
	if result := fn.Signature().Results().At(0); result.Name() != "" {
		for _, value := range tr.writes[result.Origin()] {
			tr.follow(value, into)
		}
	}
}

func (tr *tracer) followElements(ranged ast.Expr, into *traced) {
	switch expr := ast.Unparen(ranged).(type) {
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			if pair, keyed := element.(*ast.KeyValueExpr); keyed {
				element = pair.Value
			}
			tr.follow(located{expr: element}, into)
		}
		return
	case *ast.Ident:
		variable, ok := tr.info.Uses[expr].(*types.Var)
		if !ok {
			break
		}
		variable = variable.Origin()
		stored := tr.writes[variable]
		if _, isParam := tr.params[variable]; isParam || tr.opaque[variable] != "" || len(stored) == 0 ||
			variable.IsField() || variable.Pkg() != tr.pass.Pkg ||
			variable.Exported() && variable.Parent() == variable.Pkg().Scope() ||
			slices.ContainsFunc(stored, func(value located) bool { return value.kind != plainValue }) {
			break
		}
		if tr.following[variable] {
			return
		}
		tr.following[variable] = true
		defer delete(tr.following, variable)
		for _, value := range stored {
			tr.followElements(value.expr, into)
		}
		return
	}
	into.fault(ranged.Pos(), "an element of "+types.ExprString(ranged))
}

func isInterfaceMethod(fn *types.Func) bool {
	receiver := fn.Signature().Recv()
	return receiver != nil && types.IsInterface(receiver.Type())
}

func functionName(fn *types.Func) string {
	name := fn.Name()
	if receiver := fn.Signature().Recv(); receiver != nil {
		typ := receiver.Type()
		if pointer, ok := typ.(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		if named, ok := types.Unalias(typ).(*types.Named); ok {
			name = named.Obj().Name() + "." + name
		}
	}
	if fn.Pkg() != nil {
		name = fn.Pkg().Name() + "." + name
	}
	return name
}
