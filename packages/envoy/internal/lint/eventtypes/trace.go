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

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// valueKind is how a stored value holds what it stores.
type valueKind uint8

const (
	// plainValue is the value of its expression.
	plainValue valueKind = iota
	// elementValue is an element of its expression, which a range statement ranges over.
	elementValue
	// unfollowedValue is one of the several values of its expression, a value a compound
	// assignment builds from the one before, or a key a range statement ranges over, none of which
	// the rule follows.
	unfollowedValue
)

// located is one value of the package's source, and how what holds it holds it.
type located struct {
	expr ast.Expr
	kind valueKind
}

// paramPlace is a parameter of a function the package declares: which function, and its position.
type paramPlace struct {
	fn       *types.Func
	index    int
	variadic bool
}

// placedCall is one call of a function or method; shift is 1 for a method expression
// (T.method(receiver, ...)), whose first argument is the receiver.
type placedCall struct {
	call   *ast.CallExpr
	callee *types.Func
	shift  int
}

// root is one value the package gives an event's type, or hands to another package's sink, and
// where: the place a Write or a Fault names as its Into.
type root struct {
	value located
	into  token.Pos
}

// traced is what following a value found: each string it can hold, with where each is written,
// and each value on the way the rule cannot follow.
type traced struct {
	texts  map[string][]token.Pos
	faults []placed
}

// placed is one value the rule cannot follow, and what it is.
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

// tracer follows the values the package's non-test files give an event's type back to the
// strings they can hold (the shapes the package comment names).
type tracer struct {
	pass *analysis.Pass
	info *types.Info

	// writes is every value the files store in each variable and struct field.
	writes map[*types.Var][]located
	// params places each parameter of a function or method the files declare.
	params map[*types.Var]paramPlace
	// declared is each function or method the files declare with a body.
	declared map[*types.Func]bool
	// calls is every call of each function or method of the package; interfaceCalls is every call
	// of an interface method, by the method's Id.
	calls          map[*types.Func][]placedCall
	interfaceCalls map[string][]placedCall
	// results is each value a declared function of one result returns.
	results map[*types.Func][]located
	// asValues are the functions the files use other than by calling them.
	asValues map[*types.Func]bool
	// opaque are the variables whose value the rule does not follow, each with the fault a value
	// that reaches one is: the parameters of every function literal, whose calls it does not
	// follow, and the receivers of the functions the files declare. A value that reaches one is a
	// fault even where the body also stores in it.
	opaque map[*types.Var]string
	// following are the variables and functions being followed, which a cycle reaches again.
	following map[types.Object]bool

	// roots is each value the package gives an event's type, or hands to another package's sink;
	// into is the root being followed.
	roots []root
	into  token.Pos
	// joining counts the concatenations being followed: a value reached beneath one is joined to
	// another string before it becomes an event's type.
	joining int
	// found and faults are what following the roots found.
	found  []Write
	faults []Fault
	// sinkParams and sinkVars are the package's exported functions, fields and variables the rule
	// followed, each with the first root it followed them from; unstored is each of those fields
	// and variables the package stores no value in, with where the rule first read it. stores is
	// the Key of each other package's sink the package stores a value in.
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

// declare records each function and method file declares with a body, its parameters, and, for
// one of one result, each value it returns.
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

// index records what file stores, calls and uses as a value, and the parameters of its function
// literals.
func (tr *tracer) index(file *ast.File) {
	called := map[*ast.Ident]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			// A compound assignment (s += x) stores a value built from the one before, and so does
			// one of several results (a, b := f()): the rule follows neither.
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

// foreignCall makes a root of each argument call passes to a parameter its callee, a function of
// another package, marks as a sink.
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

// arguments is each argument call passes to the parameter at index of its callee, or the problem
// that keeps the rule from telling.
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

// store records value as written into the variable or field target names, if it names one.
func (tr *tracer) store(target ast.Expr, value located) {
	var object types.Object
	switch e := ast.Unparen(target).(type) {
	case *ast.Ident:
		if object = tr.info.Defs[e]; object == nil {
			object = tr.info.Uses[e]
		}
	case *ast.IndexExpr:
		// An element write (v[i] = x) changes what v holds in a way the rule does not follow, so a
		// range over v is a fault.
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

// indexLiteral records each field a struct literal writes: by its key, or, where the literal names
// its type, by its position.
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

// literalStruct is the struct a literal builds, as its type information holds it, so a literal
// whose type is elided (an element of a slice, array or map literal, or under &) names one too;
// nil for any other literal.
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

// callee is the function or method a call names, the shift of its arguments, and the identifier
// that names it.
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

// collectRoots makes a root of each value the package stores in model.Event's Type, and in a
// field or variable of another package that is a sink.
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

// isEventType is whether variable is model.Event's Type field.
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

// followRoots follows each root and records what it found as Writes and Faults.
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

// rootFault records a fault no root's following found: at is the value, into where it would
// become an event's type.
func (tr *tracer) rootFault(at, into token.Pos, what string) {
	tr.faults = append(tr.faults, Fault{At: tr.site(at), What: what, Into: tr.site(into)})
}

// site names pos, a position in a file of the pass's package.
func (tr *tracer) site(pos token.Pos) report.Site {
	site, _ := report.SiteOf(tr.pass, pos)
	return site
}

// exportSinks exports the object fact of each exported function, field and variable of the
// package the rule followed, so the packages that import it follow what they pass and store there.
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

// unstoredSinks is each exported field and variable of the package the rule followed that the
// package stores no value in, by its sinkVar Key, with the fault the root reports where no package
// the server reaches stores one.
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

// follow adds what value can hold to into, or the fault that it cannot be followed.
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

// constant is the value of expr where it is a string constant.
func (tr *tracer) constant(expr ast.Expr) (string, bool) {
	value := tr.info.Types[expr].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// followConcatenation adds each string a + chain can hold: each of its head's strings joined to
// each of its tail's, with the faults of both. A side that holds no string and no fault (another
// event's type, or its own value reached again through a cycle) would leave the product empty
// and pass, so it is a fault.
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

// followObject follows a variable or field through every value stored in it and, for a parameter,
// every argument passed to it. It answers false for an object it cannot follow, which its caller
// reports as the value's expression.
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
		// The type of another event holds what that event's writer set, a root of the writer's
		// own pass, or what a row of the log holds, which a writer set when it appended the row.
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

// describe names a field or a package-level variable in a message.
func describe(variable *types.Var) string {
	if variable.IsField() {
		return "the field " + variable.Name()
	}
	return "the variable " + variable.Name()
}

// followArguments follows the argument each call of the package passes to a parameter: a call of
// its function, and, for a method, a call of an interface method with the method's Id and
// signature. A parameter of an exported function is a sink besides, whose calls in other packages
// their own passes follow.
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

// followCall follows a conversion through its operand, and a call of a function or method of the
// package of one result through each value it returns; it reports a call of any other.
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

// followElements follows each element of what a range statement ranges over: a literal, or a
// variable that only literals are stored in.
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
			// Another package may store in an exported package-level variable.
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

// isInterfaceMethod is whether fn is a method of an interface.
func isInterfaceMethod(fn *types.Func) bool {
	receiver := fn.Signature().Recv()
	return receiver != nil && types.IsInterface(receiver.Type())
}

// functionName names fn in a message: "<package>.F", "<package>.T.M", or "<package>.M" for a
// method of an interface literal.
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
