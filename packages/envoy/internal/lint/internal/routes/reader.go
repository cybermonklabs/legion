package routes

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The reader of package api's declarations: each declareRoute and declareRow call of its route
// files and the fields of each (reader.table), the going catalogue's /api/v2 bindings
// (ReadBindings), and each declareCapabilityJudge call (ReadJudges).

// reader reads the declarations of the pass of package api.
type reader struct {
	pass   *analysis.Pass
	result *Result
	// values is the value of each package-level variable of the package's non-test files that is
	// declared one name to one value, which a declaration may name for its scopes or its arms.
	values map[*types.Var]ast.Expr
}

// declaredForm is how a route file writes each kind of declaration, which an Unread of a whole
// declaration names.
const declaredForm = "the reader knows a route as `var _ = declareRoute(routeDecl{…})` and `var _ = declareRow(func(s *server) routeRow { …; return routeRow{…} })`, " +
	"the function's last statement its only return and no statement of it a defer, each literal's fields named"

// table reads every declaration of the pass's non-test files.
func (r *reader) table() {
	var files []*ast.File
	for _, file := range r.pass.Files {
		name := r.pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, file)
		}
	}
	declare := map[string]*types.Func{}
	for _, name := range []string{"declareRoute", "declareRow"} {
		function, ok := r.pass.Pkg.Scope().Lookup(name).(*types.Func)
		if !ok {
			r.unreadable(token.NoPos, fmt.Sprintf("package api declares no function %s, so the reader finds none of the routes it would declare; %s", name, declaredForm))
			continue
		}
		declare[name] = function
	}
	for name, value := range astread.Vars(files) {
		if object, ok := r.pass.TypesInfo.Defs[name].(*types.Var); ok {
			r.values[object] = value
		}
	}
	for _, file := range files {
		// Each call that is a package-level variable's value is one the package initializes
		// before any of its functions runs; any other call is no declaration the reader knows.
		atPackageLevel := map[*ast.CallExpr]bool{}
		for _, declaration := range file.Decls {
			if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.VAR {
				for _, spec := range general.Specs {
					for _, value := range spec.(*ast.ValueSpec).Values {
						if call, ok := ast.Unparen(value).(*ast.CallExpr); ok {
							atPackageLevel[call] = true
						}
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := ast.Unparen(call.Fun).(*ast.Ident)
			if !ok {
				return true
			}
			called := r.pass.TypesInfo.Uses[name]
			kind := ""
			for _, declared := range []string{"declareRoute", "declareRow"} {
				if function := declare[declared]; function != nil && called == function {
					kind = declared
				}
			}
			switch {
			case kind == "":
				return true
			case !atPackageLevel[call]:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s that is no package-level variable's value, which the server's registry holds only once the call runs; %s", kind, declaredForm))
			case len(call.Args) != 1:
				r.unreadable(call.Pos(), fmt.Sprintf("a call of %s with %d arguments; %s", kind, len(call.Args), declaredForm))
			default:
				r.declaration(r.pass.Fset.File(file.Pos()).Name(), call, kind == "declareRow")
			}
			// A call inside this one's argument, such as one in a row's function, is no
			// package-level variable's value, and the walk goes on to list it.
			return true
		})
	}
	// Each Declared points at its own entry of the table, which is whole once every declaration
	// is read.
	for index := range r.result.Declared {
		r.result.Declared[index].Declaration = &r.result.Table.Declarations[index]
	}
	for _, name := range []string{"routeDecl", "routeRow"} {
		r.coverFields(name)
	}
	judged, faults := ReadJudges(r.pass, files)
	for _, each := range judged {
		r.result.Table.Judges = append(r.result.Table.Judges, each.Judge.Origin().FullName())
		if each.BodyTargets != nil {
			r.result.Table.Judges = append(r.result.Table.Judges, each.BodyTargets.Origin().FullName())
		}
	}
	r.result.Table.JudgeUnread = len(faults) > 0
	r.result.Table.BoundUnread = true
	if literal, ok := ast.Unparen(astread.Value(files, "goingToolRoutesV2")).(*ast.CompositeLit); ok {
		bindings, unread := ReadBindings(r.pass, literal)
		for _, each := range bindings {
			r.result.Table.Bound = append(r.result.Table.Bound, each.Route)
		}
		r.result.Table.BoundUnread = len(unread) > 0
	}
}

// Binding is one /api/v2 row of goingToolRoutesV2, the going catalogue's table: the tool, the
// route it writes ("<METHOD> <pattern>"), and where.
type Binding struct {
	Tool, Route string
	At          token.Pos
}

// BindingFault is a part of goingToolRoutesV2 its reader cannot read, and where.
type BindingFault struct {
	At   token.Pos
	What string
}

// ReadBindings reads literal, the value of goingToolRoutesV2, into its rows, with each part it
// cannot read; a tool whose rows are nil binds no route.
func ReadBindings(pass *analysis.Pass, literal *ast.CompositeLit) ([]Binding, []BindingFault) {
	var bindings []Binding
	var faults []BindingFault
	unread := func(at token.Pos, what string) {
		faults = append(faults, BindingFault{At: at, What: what})
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			unread(element.Pos(), "an entry")
			continue
		}
		tool, ok := astread.StringValue(pass, pair.Key)
		if !ok {
			unread(pair.Key.Pos(), "a tool")
			continue
		}
		if ident, isNil := ast.Unparen(pair.Value).(*ast.Ident); isNil && ident.Name == "nil" {
			continue
		}
		rows, ok := ast.Unparen(pair.Value).(*ast.CompositeLit)
		if !ok {
			unread(pair.Value.Pos(), "the rows of "+tool)
			continue
		}
		for _, each := range rows.Elts {
			fields, ok := ast.Unparen(each).(*ast.CompositeLit)
			if !ok {
				unread(each.Pos(), "a row of "+tool)
				continue
			}
			var method, pattern string
			var methodRead, patternRead bool
			for _, field := range fields.Elts {
				keyed, ok := field.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				switch key, _ := keyed.Key.(*ast.Ident); {
				case key == nil:
				case key.Name == "Method":
					method, methodRead = astread.StringValue(pass, keyed.Value)
				case key.Name == "Pattern":
					pattern, patternRead = astread.StringValue(pass, keyed.Value)
				}
			}
			if !methodRead || !patternRead {
				unread(each.Pos(), "the method or the pattern of a row of "+tool)
				continue
			}
			bindings = append(bindings, Binding{Tool: tool, Route: method + " " + pattern, At: each.Pos()})
		}
	}
	return bindings, faults
}

// Judged is what one declareCapabilityJudge call declares: the route it judges ("<METHOD>
// /api/v2<pattern>"), its judge, the read of a step's body-named targets its readsBodyTargets
// option gives (nil for none), and where.
type Judged struct {
	Route              string
	Judge, BodyTargets *types.Func
	At                 token.Pos
}

// JudgeFault is what ReadJudges cannot read of a declareCapabilityJudge call, or a second
// declaration of a route: what failed (Kind), the route the call names where the reader read one,
// and where.
type JudgeFault struct {
	At    token.Pos
	Kind  JudgeFaultKind
	Route string
}

// JudgeFaultKind is what failed in a JudgeFault.
type JudgeFaultKind int

const (
	// JudgeArguments is a call with fewer arguments than a route and a judge.
	JudgeArguments JudgeFaultKind = iota + 1
	// JudgeRoute is a route that is no string the reader can read.
	JudgeRoute
	// JudgeFunc is a judge that names no function or method in place.
	JudgeFunc
	// JudgeSecond is a second declaration of Route.
	JudgeSecond
	// JudgeOption is an option of Route that is neither judgeReadsTargets nor
	// readsBodyTargets((*server).<read>).
	JudgeOption
)

// ReadJudges reads each declareCapabilityJudge("<METHOD> /api/v2<pattern>", (*server).<judge>,
// <option>…) call of files, package api's non-test files, in source order, with each call or
// option it cannot read and each second declaration of a route. An option is judgeReadsTargets,
// which gives no function, or readsBodyTargets((*server).<read>); any other one is a fault, since
// it could give a read of a body's targets that no walk of the census would start from.
func ReadJudges(pass *analysis.Pass, files []*ast.File) ([]Judged, []JudgeFault) {
	scope := pass.Pkg.Scope()
	declare, _ := scope.Lookup("declareCapabilityJudge").(*types.Func)
	if declare == nil {
		return nil, nil
	}
	readsTargets := scope.Lookup("judgeReadsTargets")
	bodyTargets, _ := scope.Lookup("readsBodyTargets").(*types.Func)
	var judged []Judged
	var faults []JudgeFault
	declared := map[string]bool{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || funcValue(pass, call.Fun) != declare {
				return true
			}
			fault := func(kind JudgeFaultKind, route string) {
				faults = append(faults, JudgeFault{At: call.Pos(), Kind: kind, Route: route})
			}
			if len(call.Args) < 2 {
				fault(JudgeArguments, "")
				return true
			}
			route, readable := astread.StringValue(pass, call.Args[0])
			judge := funcValue(pass, call.Args[1])
			switch {
			case !readable:
				fault(JudgeRoute, "")
				return true
			case judge == nil:
				fault(JudgeFunc, route)
				return true
			case declared[route]:
				fault(JudgeSecond, route)
				return true
			}
			declared[route] = true
			each := Judged{Route: route, Judge: judge, At: call.Pos()}
			for _, option := range call.Args[2:] {
				if named, ok := ast.Unparen(option).(*ast.Ident); ok && readsTargets != nil && pass.TypesInfo.Uses[named] == readsTargets {
					continue
				}
				var read *types.Func
				if given, ok := ast.Unparen(option).(*ast.CallExpr); ok && bodyTargets != nil && funcValue(pass, given.Fun) == bodyTargets && len(given.Args) == 1 {
					read = funcValue(pass, given.Args[0])
				}
				if read == nil {
					fault(JudgeOption, route)
					continue
				}
				each.BodyTargets = read
			}
			judged = append(judged, each)
			return true
		})
	}
	return judged, faults
}

// funcValue is the function or method value names in place, instantiated or not: a function's
// name, a method expression or a method value; nil for a literal, a variable, a field or any other
// value.
func funcValue(pass *analysis.Pass, value ast.Expr) *types.Func {
	expression := ast.Unparen(value)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		expression = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expression = ast.Unparen(generic.X)
	}
	var named *ast.Ident
	switch e := expression.(type) {
	case *ast.Ident:
		named = e
	case *ast.SelectorExpr:
		named = e.Sel
	}
	fn, _ := pass.TypesInfo.Uses[named].(*types.Func)
	return fn
}

// coverFields lists as unreadable each field of the package's struct name that the reader neither
// reads (readFields) nor names in Unmodelled, at the field. A package that declares no such
// struct lists nothing here: its declare function's absence, or its declarations', says so.
func (r *reader) coverFields(name string) {
	declared, ok := r.pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return
	}
	shape, ok := declared.Type().Underlying().(*types.Struct)
	if !ok {
		return
	}
	for index := range shape.NumFields() {
		field := shape.Field(index)
		if _, unmodelled := Unmodelled[name][field.Name()]; unmodelled || slices.Contains(readFields[name], field.Name()) {
			continue
		}
		r.unreadable(field.Pos(), fmt.Sprintf("%s's field %s is one the route reader neither reads nor names in routes.Unmodelled: "+
			"read it into the declaration where it changes what a rule about routes reads of a route, as NoRequestKey decides whether register keys it, "+
			"or name it in routes.Unmodelled with why no such rule depends on it", name, field.Name()))
	}
}

// unreadable lists what the reader could not read at all: a declaration, a declare function the
// package lacks, or a field of routeDecl or routeRow it neither reads nor names in Unmodelled.
func (r *reader) unreadable(at token.Pos, why string) {
	r.result.Table.Unreadable = append(r.result.Table.Unreadable, Unread{Site: r.site(at), Why: why, pos: at})
}

// site is at as a report.Site, the zero Site where at is token.NoPos.
func (r *reader) site(at token.Pos) report.Site {
	site, _ := report.SiteOf(r.pass, at)
	return site
}

// literal is the routeDecl or routeRow literal call declares, or nil where call writes it in a
// form the reader does not know.
func (r *reader) literal(call *ast.CallExpr, row bool) *ast.CompositeLit {
	argument := ast.Unparen(call.Args[0])
	if row {
		function, ok := argument.(*ast.FuncLit)
		if !ok || len(function.Body.List) == 0 {
			return nil
		}
		returned, ok := function.Body.List[len(function.Body.List)-1].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 || !returnsOnly(function.Body, returned) {
			return nil
		}
		argument = ast.Unparen(returned.Results[0])
	}
	literal, ok := argument.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	want := "routeDecl"
	if row {
		want = "routeRow"
	}
	if named, ok := r.pass.TypesInfo.TypeOf(literal).(*types.Named); !ok || named.Obj().Pkg() != r.pass.Pkg || named.Obj().Name() != want {
		return nil
	}
	return literal
}

// returnsOnly reports whether last is the only way body's function gives its row: no other return
// and no defer, outside the function literals body holds, whose returns and defers end those
// functions alone. Another return would declare a row the reader never reads whenever the function
// takes it, and a deferred call runs after last, where it can change a named result or recover a
// panic into a zero row.
func returnsOnly(body *ast.BlockStmt, last *ast.ReturnStmt) bool {
	only := true
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			only = only && node == last
		case *ast.DeferStmt:
			only = false
		}
		return only
	})
	return only
}

// declaration reads the declaration call makes in file.
func (r *reader) declaration(file string, call *ast.CallExpr, row bool) {
	literal := r.literal(call, row)
	if literal == nil {
		r.unreadable(call.Pos(), "a declaration whose argument the reader cannot read; "+declaredForm)
		return
	}
	fields, ok := keyed(literal)
	if !ok {
		r.unreadable(call.Pos(), "a declaration whose literal does not name each of its fields; "+declaredForm)
		return
	}
	read := &Declared{Declaration: &Declaration{Site: r.site(call.Pos()), Row: row}, Call: call, File: file, Fields: fields}
	declaration := read.Declaration
	unread := func(field string, at ast.Node, why string) {
		pos := call.Pos()
		if at != nil {
			pos = at.Pos()
		}
		declaration.Unread = append(declaration.Unread, Unread{Site: r.site(pos), Field: field, Why: why, pos: pos})
	}

	if method, ok := fields[FieldMethod]; !ok {
		unread(FieldMethod, nil, "a declaration that names no Method")
	} else if declaration.Method, ok = r.httpMethod(method); !ok {
		unread(FieldMethod, method, "a Method that is no Method constant of net/http")
	}
	if pattern, ok := fields[FieldPattern]; !ok {
		unread(FieldPattern, nil, "a declaration that names no Pattern")
	} else if declaration.Pattern, ok = r.pattern(pattern); !ok {
		unread(FieldPattern, pattern, "a Pattern that is neither a string literal nor a string constant")
	}
	if handler, ok := fields[FieldHandler]; !ok {
		unread(FieldHandler, nil, "a declaration that names no Handler")
	} else if read.Handler = r.handler(handler); read.Handler == nil {
		unread(FieldHandler, handler, "a Handler that is no method of package api, as (*server).name or s.name writes one")
	} else {
		declaration.Handler = read.Handler.FullName()
	}
	if scopes, ok := fields[FieldOAuthScopes]; ok {
		if declaration.Scopes, ok = r.scopes(scopes); !ok {
			unread(FieldOAuthScopes, scopes, "OAuthScopes that are neither a literal of string constants nor a package-level variable holding one")
		}
	}

	var shape routeShape
	if value, ok := fields[FieldShape]; ok {
		if shape, ok = r.shape(value); !ok {
			unread(FieldShape, value, "a Shape that is no routeShape literal naming each field, whose Params and Request hold values of a type that is no interface and whose Multipart is a constant")
		}
	}

	if !row {
		if hook, ok := fields[FieldTestHook]; ok {
			if declaration.TestHook, ok = r.boolean(hook); !ok {
				unread(FieldTestHook, hook, "a TestHook that is no constant")
			}
		}
		read.Query, read.Request, declaration.Multipart = shape.params, shape.request, shape.multipart
	} else {
		if versions, ok := fields[FieldVersions]; ok {
			if declaration.OnlyV2, ok = r.onlyV2(versions); !ok {
				unread(FieldVersions, versions, "Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with")
			}
		}
		if marked, ok := fields[FieldOfINFRA979]; ok {
			if declaration.OfINFRA979, ok = r.boolean(marked); !ok {
				unread(FieldOfINFRA979, marked, "an OfINFRA979 that is no constant")
			}
		}
		if exempt, ok := fields[FieldNoRequestKey]; ok {
			if declaration.NoRequestKey, ok = r.boolean(exempt); !ok {
				unread(FieldNoRequestKey, exempt, "a NoRequestKey that is no constant")
			}
		}
		if query, ok := fields[FieldQuery]; ok {
			if read.Query, ok = r.typeOf(query); !ok {
				unread(FieldQuery, query, "a Query holding a value of an interface type, whose own type the reader cannot tell")
			}
		}
		var body types.Type
		bodyRead := true
		if value, ok := fields[FieldBody]; ok {
			var kind string
			var arms []Arm
			if kind, arms, body, bodyRead = r.body(value); bodyRead {
				declaration.BodyKind, declaration.Arms = kind, arms
			} else {
				unread(FieldBody, value, "a Body that is no requestBody literal naming each field, whose Kind is a constant, whose Type holds a value of a type that is no interface, "+
					"and whose Arms are a map literal, or a package-level variable holding one, of string constants to such values")
			}
		}
		// An unreadable Body leaves what it decides at its zero: its kind, its arms, and the
		// request and multipart its kind picks.
		if bodyRead {
			switch declaration.BodyKind {
			case "bodyJSON", "bodyUpload":
				read.Request, declaration.Multipart = body, declaration.BodyKind == "bodyUpload"
			default:
				read.Request, declaration.Multipart = shape.request, shape.multipart
			}
		}
	}
	if read.Query != nil {
		declaration.Query = types.TypeString(read.Query, nil)
	}
	if read.Request != nil {
		declaration.Request = types.TypeString(read.Request, nil)
	}
	r.result.Declared = append(r.result.Declared, *read)
	r.result.Table.Declarations = append(r.result.Table.Declarations, *declaration)
}

// routeShape is what the reader reads of a routeShape: the request it declares.
type routeShape struct {
	params, request types.Type
	multipart       bool
}

// shape reads a routeShape literal, and is false where it cannot.
func (r *reader) shape(expression ast.Expr) (shape routeShape, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return shape, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return shape, false
	}
	if params, named := fields["Params"]; named {
		if shape.params, ok = r.typeOf(params); !ok {
			return shape, false
		}
	}
	if request, named := fields["Request"]; named {
		if shape.request, ok = r.typeOf(request); !ok {
			return shape, false
		}
	}
	if multipart, named := fields["Multipart"]; named {
		if shape.multipart, ok = r.boolean(multipart); !ok {
			return shape, false
		}
	}
	return shape, true
}

// keyed is each field of literal by its name, and false where an element names no field.
func keyed(literal *ast.CompositeLit) (map[string]ast.Expr, bool) {
	fields := make(map[string]ast.Expr, len(literal.Elts))
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil, false
		}
		key, ok := pair.Key.(*ast.Ident)
		if !ok {
			return nil, false
		}
		fields[key.Name] = pair.Value
	}
	return fields, true
}

// constantOf is the constant expression names, a name or a qualified name, or nil.
func (r *reader) constantOf(expression ast.Expr) *types.Const {
	switch name := ast.Unparen(expression).(type) {
	case *ast.Ident:
		object, _ := r.pass.TypesInfo.Uses[name].(*types.Const)
		return object
	case *ast.SelectorExpr:
		object, _ := r.pass.TypesInfo.Uses[name.Sel].(*types.Const)
		return object
	}
	return nil
}

// httpMethod is the method a Method constant of net/http names.
func (r *reader) httpMethod(expression ast.Expr) (string, bool) {
	object := r.constantOf(expression)
	if object == nil || object.Pkg() == nil || object.Pkg().Path() != "net/http" || !strings.HasPrefix(object.Name(), "Method") || object.Val().Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(object.Val()), true
}

// pattern is the value of a string literal or of a string constant.
func (r *reader) pattern(expression ast.Expr) (string, bool) {
	expression = ast.Unparen(expression)
	if literal, ok := expression.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		text, err := strconv.Unquote(literal.Value)
		return text, err == nil
	}
	if object := r.constantOf(expression); object != nil && object.Val().Kind() == constant.String {
		return constant.StringVal(object.Val()), true
	}
	return "", false
}

// handler is the method of the package that a method expression or a method value names, or
// nil.
func (r *reader) handler(expression ast.Expr) *types.Func {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection := r.pass.TypesInfo.Selections[selector]
	if selection == nil || (selection.Kind() != types.MethodVal && selection.Kind() != types.MethodExpr) {
		return nil
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Pkg() != r.pass.Pkg {
		return nil
	}
	return method
}

// boolean is the value of a boolean constant expression.
func (r *reader) boolean(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(value), true
}

// onlyV2 is whether a constant Versions is the package's onlyV2; false where Versions is no
// constant or the package declares no constant onlyV2 to compare it with.
func (r *reader) onlyV2(expression ast.Expr) (bool, bool) {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil {
		return false, false
	}
	only, ok := r.pass.Pkg.Scope().Lookup("onlyV2").(*types.Const)
	if !ok {
		return false, false
	}
	return constant.Compare(value, token.EQL, only.Val()), true
}

// typeOf is the type of the value expression holds, nil for the literal nil, and false where its
// type is an interface, whose value's own type the reader cannot tell.
func (r *reader) typeOf(expression ast.Expr) (types.Type, bool) {
	held := r.pass.TypesInfo.TypeOf(expression)
	switch {
	case held == nil:
		return nil, false
	case types.Identical(held, types.Typ[types.UntypedNil]):
		return nil, true
	case types.IsInterface(held):
		return nil, false
	}
	return held, true
}

// literalValue is expression as a composite literal: itself, or the value of the package-level
// variable it names.
func (r *reader) literalValue(expression ast.Expr) (*ast.CompositeLit, bool) {
	expression = ast.Unparen(expression)
	if name, ok := expression.(*ast.Ident); ok {
		if object, ok := r.pass.TypesInfo.Uses[name].(*types.Var); ok {
			expression = ast.Unparen(r.values[object])
		}
	}
	literal, ok := expression.(*ast.CompositeLit)
	return literal, ok
}

// scopes is the string constants of a scope set: a literal, or a package-level variable holding
// one.
func (r *reader) scopes(expression ast.Expr) ([]string, bool) {
	literal, ok := r.literalValue(expression)
	if !ok {
		return nil, false
	}
	scopes := make([]string, 0, len(literal.Elts))
	for _, element := range literal.Elts {
		value := r.pass.TypesInfo.Types[element].Value
		if value == nil || value.Kind() != constant.String {
			return nil, false
		}
		scopes = append(scopes, constant.StringVal(value))
	}
	return scopes, true
}

// body reads a routeRow's Body: the name of the bodyKind constant its Kind names, its arms, and
// the type its Type holds; ok is false where it cannot read one of them.
func (r *reader) body(expression ast.Expr) (kind string, arms []Arm, held types.Type, ok bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return "", nil, nil, false
	}
	fields, ok := keyed(literal)
	if !ok {
		return "", nil, nil, false
	}
	if value, named := fields["Kind"]; named {
		object := r.constantOf(value)
		if object == nil {
			return "", nil, nil, false
		}
		kind = object.Name()
	}
	if value, named := fields["Type"]; named {
		if held, ok = r.typeOf(value); !ok {
			return "", nil, nil, false
		}
	}
	if value, named := fields["Arms"]; named {
		listed, ok := r.literalValue(value)
		if !ok {
			return "", nil, nil, false
		}
		arms = make([]Arm, 0, len(listed.Elts))
		for _, element := range listed.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				return "", nil, nil, false
			}
			key := r.pass.TypesInfo.Types[pair.Key].Value
			arm, ok := r.typeOf(pair.Value)
			if key == nil || key.Kind() != constant.String || !ok || arm == nil {
				return "", nil, nil, false
			}
			arms = append(arms, Arm{Value: constant.StringVal(key), Type: types.TypeString(arm, nil)})
		}
		slices.SortFunc(arms, func(a, b Arm) int { return strings.Compare(a.Value, b.Value) })
	}
	return kind, arms, held, true
}
